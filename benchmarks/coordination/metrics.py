"""Machine-readable raw row logging, distribution summaries, uncertainty intervals, and environment pinning."""

from __future__ import annotations

from dataclasses import asdict, dataclass
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import subprocess
from typing import Iterable


BYTES_DISCLAIMER = (
    "Measured wire, stdio, and queue-file bytes reflect local transport serialization on defined boundaries only; "
    "they do not measure LLM prompt/completion tokens and do not establish token savings or overall superiority."
)


def sha256_file(path: Path | None) -> str | None:
    if path is None or not path.is_file():
        return None
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        while chunk := handle.read(65536):
            digest.update(chunk)
    return digest.hexdigest()


def _verify_owner_only_dir(path: Path) -> None:
    if not path.is_dir() or path.is_symlink():
        raise ValueError(f"owner-only non-symlink directory required: {path}")
    st = path.stat()
    if st.st_uid != os.getuid() or (st.st_mode & 0o777) != 0o700:
        raise ValueError(f"directory must already be owner-only (0700): {path}")


def ensure_private_output_dir(output_dir: Path, repo_root: Path) -> Path:
    """Resolve and verify or create a 0700 private output directory outside the git checkout.

    Never deletes, overwrites, or chmods preexisting directories.
    """
    expanded = output_dir.expanduser()
    if expanded.is_symlink():
        raise ValueError(f"refusing symlink output directory: {expanded}")
    resolved = expanded.resolve()
    repo_resolved = repo_root.resolve()
    if resolved == repo_resolved or repo_resolved in resolved.parents:
        raise ValueError(
            f"refusing to write raw benchmark outputs inside git checkout ({resolved}); use a private ~/.cache directory"
        )
    if resolved.exists():
        _verify_owner_only_dir(resolved)
        return resolved
    missing: list[Path] = []
    cur = resolved
    while not cur.exists():
        if cur.is_symlink():
            raise ValueError(f"refusing symlink ancestor: {cur}")
        missing.append(cur)
        parent = cur.parent
        if parent == cur:
            break
        cur = parent
    if not cur.is_dir() or cur.is_symlink():
        raise ValueError(f"invalid parent directory: {cur}")
    for child in reversed(missing):
        os.mkdir(child, 0o700)
    return resolved


def refuse_existing_output_paths(paths: tuple[Path, ...] | list[Path]) -> None:
    """Refuse preexisting files, directories, or symlinks at report targets."""
    for path in paths:
        if os.path.lexists(path):
            raise FileExistsError(f"refusing preexisting or symlink output path: {path}")


def write_private_text(path: Path, text: str) -> None:
    if os.path.lexists(path):
        raise FileExistsError(f"refusing preexisting or symlink output path: {path}")
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0)
    fd = os.open(path, flags, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        handle.write(text)


def read_machine_class() -> dict[str, object]:
    """Return a sanitized hardware/OS summary without hostnames or user paths."""
    cpu_model = "unknown"
    mem_gib = None
    try:
        for line in Path("/proc/cpuinfo").read_text(encoding="utf-8").splitlines():
            if line.lower().startswith("model name"):
                _, val = line.split(":", 1)
                cpu_model = val.strip()
                break
    except OSError:
        pass
    try:
        for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
            if line.startswith("MemTotal:"):
                kb = int(line.split()[1])
                mem_gib = round(kb / (1024 * 1024), 2)
                break
    except (OSError, ValueError):
        pass
    return {
        "os": platform.system(),
        "kernel_release": platform.release(),
        "arch": platform.machine(),
        "cpu_count": os.cpu_count(),
        "cpu_model": cpu_model,
        "mem_gib": mem_gib,
    }


def _cmd_version(argv: list[str]) -> str:
    try:
        res = subprocess.run(argv, capture_output=True, text=True, timeout=5, check=False)
        if res.returncode == 0:
            return res.stdout.strip().splitlines()[0]
    except (OSError, subprocess.SubprocessError):
        pass
    return "unknown"


def benchmarks_tree_sha256(repo_root: Path) -> str:
    """Deterministic digest of benchmarks/coordination source files even outside a .git checkout."""
    bench_dir = repo_root / "benchmarks" / "coordination"
    digest = hashlib.sha256()
    if not bench_dir.is_dir():
        return "missing"
    for p in sorted(bench_dir.iterdir()):
        if p.is_file() and p.suffix in (".py", ".md"):
            digest.update(p.name.encode("utf-8"))
            digest.update(b"\0")
            digest.update(hashlib.sha256(p.read_bytes()).digest())
    return digest.hexdigest()


def git_head_commit(repo_root: Path) -> str:
    try:
        res = subprocess.run(
            ["git", "-C", str(repo_root), "rev-parse", "HEAD"],
            capture_output=True,
            text=True,
            timeout=5,
            check=False,
        )
        if res.returncode == 0:
            return res.stdout.strip()
    except (OSError, subprocess.SubprocessError):
        pass
    return "archive_without_git"


def collect_environment_metadata(
    *,
    repo_root: Path,
    cairn_bin: Path,
    pg_bin_dir: Path | None,
    pre_fix_bin: Path | None,
    seed: int,
    pairs: int,
    warmup: int,
    order: str,
    commands: list[str],
    retry_policy: dict,
    candidate_label: str = "candidate",
    source_ref: str | None = None,
    pre_fix_ref: str | None = None,
) -> dict:
    psql_path = str(pg_bin_dir / "psql") if pg_bin_dir else "psql"
    return {
        "timestamp_utc": datetime.now(timezone.utc).isoformat(),
        "git_head": git_head_commit(repo_root),
        "source_ref": source_ref,
        "pre_fix_ref": pre_fix_ref,
        "benchmarks_tree_sha256": benchmarks_tree_sha256(repo_root),
        "candidate_label": candidate_label,
        "cairn_bin_sha256": sha256_file(cairn_bin),
        "pre_fix_bin_sha256": sha256_file(pre_fix_bin),
        "go_version": _cmd_version(["go", "version"]),
        "python_version": platform.python_version(),
        "postgres_version": _cmd_version([psql_path, "--version"]),
        "machine_class": read_machine_class(),
        "seed": seed,
        "pairs": pairs,
        "warmup_pairs": warmup,
        "order": order,
        "commands": commands,
        "retry_policy": retry_policy,
        "bytes_disclaimer": BYTES_DISCLAIMER,
    }


@dataclass
class RawRow:
    benchmark_version: str
    run_id: str
    binary_variant: str
    arm: str
    case_name: str
    pair_index: int
    is_warmup: bool
    pair_order: str
    arm_position_in_pair: int
    seed: int
    job_id: str
    correlation_id: str
    setup_ms: float
    steady_state_ms: float
    injected_wait_ms: float
    passed: bool
    group_state: str
    valid_results: int
    invalid_count: int
    missing_count: int
    expected_late_count: int
    missing_from_group: int
    siblings_preserved: int
    work_invocations_total: int
    work_invocations_by_worker: dict[str, int]
    intended_executions: int
    completions_reused: int
    duplicate_executions: int
    reexecutions: int
    sibling_reexecutions: int
    sibling_extra_queued: int
    publication_repairs: int
    duplicate_observations: int
    late_observations: int
    unmatched_observations: int
    messages_sent: int
    messages_received: int
    upstream_responses: int
    client_delivered_responses: int
    wire_bytes_tx: int
    wire_bytes_rx: int
    upstream_rx_bytes: int
    client_delivered_rx_bytes: int
    wire_bytes_total: int
    wire_bytes_boundary: str
    mcp_stdio_bytes: int
    payload_bytes: int
    setup_wire_bytes: int
    oracle_reasons: list[str]
    notes: dict[str, object]

    def to_dict(self) -> dict:
        return asdict(self)


def percentile(sorted_values: list[float], q: float) -> float:
    if not sorted_values:
        return 0.0
    if len(sorted_values) == 1:
        return float(sorted_values[0])
    pos = (len(sorted_values) - 1) * q
    lo = int(math.floor(pos))
    hi = int(math.ceil(pos))
    if lo == hi:
        return float(sorted_values[lo])
    frac = pos - lo
    return float(sorted_values[lo] * (1.0 - frac) + sorted_values[hi] * frac)


def numeric_summary(values: Iterable[float]) -> dict[str, float]:
    xs = sorted(float(v) for v in values)
    if not xs:
        return {"count": 0, "min": 0.0, "p25": 0.0, "p50": 0.0, "p75": 0.0, "p95": 0.0, "max": 0.0, "iqr": 0.0, "mean": 0.0}
    p25 = percentile(xs, 0.25)
    p75 = percentile(xs, 0.75)
    return {
        "count": len(xs),
        "min": round(xs[0], 3),
        "p25": round(p25, 3),
        "p50": round(percentile(xs, 0.50), 3),
        "p75": round(p75, 3),
        "p95": round(percentile(xs, 0.95), 3),
        "max": round(xs[-1], 3),
        "iqr": round(p75 - p25, 3),
        "mean": round(sum(xs) / len(xs), 3),
    }


def wilson_ci_95(successes: int, total: int) -> dict[str, float]:
    """95% Wilson score confidence interval for binomial pass/failure rate uncertainty."""
    if total <= 0:
        return {"rate": 0.0, "low": 0.0, "high": 0.0}
    z = 1.959963984540054
    p = successes / total
    denom = 1.0 + (z * z) / total
    center = (p + (z * z) / (2.0 * total)) / denom
    margin = (z * math.sqrt((p * (1.0 - p) + (z * z) / (4.0 * total)) / total)) / denom
    return {
        "rate": round(p, 4),
        "low": round(max(0.0, center - margin), 4),
        "high": round(min(1.0, center + margin), 4),
    }


def summarize_rows(rows: list[RawRow]) -> dict:
    """Aggregate steady-state (non-warmup) rows by (binary_variant, arm, case_name) plus paired deltas."""
    measured = [r for r in rows if not r.is_warmup]
    groups: dict[tuple[str, str, str], list[RawRow]] = {}
    for row in measured:
        groups.setdefault((row.binary_variant, row.arm, row.case_name), []).append(row)

    by_case: list[dict] = []
    for (variant, arm, case_name), items in sorted(groups.items()):
        passed_count = sum(1 for r in items if r.passed)
        failure_reasons: dict[str, int] = {}
        for r in items:
            for reason in r.oracle_reasons:
                failure_reasons[reason] = failure_reasons.get(reason, 0) + 1
        by_case.append(
            {
                "binary_variant": variant,
                "arm": arm,
                "case_name": case_name,
                "n": len(items),
                "passed": passed_count,
                "failed": len(items) - passed_count,
                "pass_rate_wilson_95": wilson_ci_95(passed_count, len(items)),
                "failure_reasons": failure_reasons,
                "setup_ms": numeric_summary(r.setup_ms for r in items),
                "steady_state_ms": numeric_summary(r.steady_state_ms for r in items),
                "injected_wait_ms": numeric_summary(r.injected_wait_ms for r in items),
                "work_invocations_total": numeric_summary(r.work_invocations_total for r in items),
                "completions_reused": numeric_summary(r.completions_reused for r in items),
                "duplicate_executions": numeric_summary(r.duplicate_executions for r in items),
                "reexecutions": numeric_summary(r.reexecutions for r in items),
                "sibling_reexecutions": numeric_summary(r.sibling_reexecutions for r in items),
                "sibling_extra_queued": numeric_summary(r.sibling_extra_queued for r in items),
                "publication_repairs": numeric_summary(r.publication_repairs for r in items),
                "siblings_preserved": numeric_summary(r.siblings_preserved for r in items),
                "invalid_count": numeric_summary(r.invalid_count for r in items),
                "missing_count": numeric_summary(r.missing_count for r in items),
                "expected_late_count": numeric_summary(r.expected_late_count for r in items),
                "missing_from_group": numeric_summary(r.missing_from_group for r in items),
                "duplicate_observations": numeric_summary(r.duplicate_observations for r in items),
                "late_observations": numeric_summary(r.late_observations for r in items),
                "unmatched_observations": numeric_summary(r.unmatched_observations for r in items),
                "messages_sent": numeric_summary(r.messages_sent for r in items),
                "messages_received": numeric_summary(r.messages_received for r in items),
                "upstream_responses": numeric_summary(r.upstream_responses for r in items),
                "client_delivered_responses": numeric_summary(r.client_delivered_responses for r in items),
                "wire_bytes_boundary": items[0].wire_bytes_boundary if items else "unknown",
                "wire_bytes_total": numeric_summary(r.wire_bytes_total for r in items),
                "upstream_rx_bytes": numeric_summary(r.upstream_rx_bytes for r in items),
                "client_delivered_rx_bytes": numeric_summary(r.client_delivered_rx_bytes for r in items),
                "mcp_stdio_bytes": numeric_summary(r.mcp_stdio_bytes for r in items),
                "payload_bytes": numeric_summary(r.payload_bytes for r in items),
                "setup_wire_bytes": numeric_summary(r.setup_wire_bytes for r in items),
            }
        )

    paired: dict[tuple[str, str, int], dict[str, RawRow]] = {}
    for row in measured:
        paired.setdefault((row.binary_variant, row.case_name, row.pair_index), {})[row.arm] = row

    paired_by_case: dict[tuple[str, str], list[tuple[RawRow, RawRow]]] = {}
    for (variant, case_name, _pair_idx), arms in sorted(paired.items()):
        if "cairn" in arms and "shell_file_queue" in arms:
            paired_by_case.setdefault((variant, case_name), []).append(
                (arms["cairn"], arms["shell_file_queue"])
            )

    paired_deltas: list[dict] = []
    for (variant, case_name), pairs_list in sorted(paired_by_case.items()):
        paired_deltas.append(
            {
                "binary_variant": variant,
                "case_name": case_name,
                "n_pairs": len(pairs_list),
                "steady_state_ms_delta_cairn_minus_baseline": numeric_summary(
                    c.steady_state_ms - b.steady_state_ms for c, b in pairs_list
                ),
                "wire_bytes_delta_cairn_minus_baseline": numeric_summary(
                    c.wire_bytes_total - b.wire_bytes_total for c, b in pairs_list
                ),
                "duplicate_executions_delta_cairn_minus_baseline": numeric_summary(
                    c.duplicate_executions - b.duplicate_executions for c, b in pairs_list
                ),
                "completions_reused_delta_cairn_minus_baseline": numeric_summary(
                    c.completions_reused - b.completions_reused for c, b in pairs_list
                ),
            }
        )

    return {
        "measured_row_count": len(measured),
        "warmup_row_count": len(rows) - len(measured),
        "by_case": by_case,
        "paired_deltas": paired_deltas,
    }


def write_jsonl(path: Path, rows: list[RawRow]) -> None:
    lines = [json.dumps(r.to_dict(), sort_keys=True) for r in rows]
    write_private_text(path, ("\n".join(lines) + "\n") if lines else "")
