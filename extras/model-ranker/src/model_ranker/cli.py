"""Command-line interface for model-ranker."""

from __future__ import annotations

import argparse
import json
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

from .aa_fetch import CODING_AGENTS_URL, MODELS_URL, AAFetchError, load_aa_data
from .cairn_sync import CairnSyncError, default_cairn_repo, sync_cairn_preferences
from .ranker import build_ranking_report
from .render import render_markdown
from .subscriptions import discover_all_subscriptions

DEFAULT_OUT_DIR = Path.home() / ".local" / "share" / "model-ranker"


def _atomic_write(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(
        mode="w",
        encoding="utf-8",
        dir=path.parent,
        prefix=f".{path.name}.",
        delete=False,
    ) as tmp:
        tmp.write(content)
        tmp_path = Path(tmp.name)
    tmp_path.replace(path)


def cmd_run(args: argparse.Namespace) -> int:
    subscribed, warnings = discover_all_subscriptions()
    if not subscribed:
        print("Error: no subscribed models discovered from local harnesses.", file=sys.stderr)
        for w in warnings:
            print(f"  warning: {w}", file=sys.stderr)
        return 1

    try:
        intelligence, coding_agents = load_aa_data(
            models_file=args.aa_models_file,
            coding_file=args.aa_coding_file,
        )
    except AAFetchError as exc:
        print(f"Error: {exc}", file=sys.stderr)
        return 2

    report = build_ranking_report(
        subscribed,
        intelligence,
        coding_agents,
        warnings=warnings,
        worker_min_score=args.worker_min_score,
        worker_max_gap=args.worker_max_gap,
        all_efforts=args.all_efforts,
        dedupe_workers=args.dedupe_workers,
        sources={
            "aa_models_url": str(args.aa_models_file) if args.aa_models_file else MODELS_URL,
            "aa_coding_agents_url": str(args.aa_coding_file) if args.aa_coding_file else CODING_AGENTS_URL,
            "aa_models_count": len(intelligence),
            "aa_coding_agents_count": len(coding_agents),
        },
    )

    out_dir: Path = args.out_dir
    day_stamp = datetime.now(timezone.utc).strftime("%Y-%m-%d")
    json_text = json.dumps(report.to_dict(), indent=2) + "\n"
    md_text = render_markdown(report)

    if not args.dry_run:
        _atomic_write(out_dir / "latest.json", json_text)
        _atomic_write(out_dir / "latest.md", md_text)
        _atomic_write(out_dir / "history" / f"{day_stamp}.json", json_text)
        _atomic_write(out_dir / "history" / f"{day_stamp}.md", md_text)

    if args.json:
        sys.stdout.write(json_text)
    elif args.print_report or args.dry_run:
        sys.stdout.write(md_text)
    else:
        print(
            f"Wrote rankings to {out_dir / 'latest.md'} and {out_dir / 'latest.json'} "
            f"(workers={len(report.workers)}, leads={len(report.leads)}, reviewers={len(report.reviewers)})"
        )

    if args.sync_cairn:
        try:
            res = sync_cairn_preferences(
                report.to_dict(),
                repo=args.cairn_repo,
                max_models=args.cairn_max_models,
                dry_run=args.dry_run,
            )
        except CairnSyncError as exc:
            print(f"Error syncing Cairn preferences: {exc}", file=sys.stderr)
            return 3
        _print_sync_summary(res)
    return 0


def _print_sync_summary(res) -> None:
    if not res.changed:
        print(f"Cairn campaign preferences already up to date (revision {res.previous_revision}).")
        return
    prefix = "(dry-run) Would update" if res.dry_run else "Updated"
    print(
        f"{prefix} Cairn campaign preferences: revision {res.previous_revision} -> {res.new_revision} "
        f"(roles: {', '.join(sorted(res.updated_roles))})"
    )
    for role, models in res.updated_roles.items():
        print(f"  {role}.preferred_models: {', '.join(models)}")


def cmd_sync_cairn(args: argparse.Namespace) -> int:
    path = args.out_dir / "latest.json"
    if not path.is_file():
        print(f"No report found at {path}; run `model-ranker run` first.", file=sys.stderr)
        return 1
    report_dict = json.loads(path.read_text(encoding="utf-8"))
    try:
        res = sync_cairn_preferences(
            report_dict,
            repo=args.cairn_repo,
            max_models=args.cairn_max_models,
            dry_run=args.dry_run,
        )
    except CairnSyncError as exc:
        print(f"Error syncing Cairn preferences: {exc}", file=sys.stderr)
        return 3
    _print_sync_summary(res)
    return 0


def cmd_show(args: argparse.Namespace) -> int:
    out_dir: Path = args.out_dir
    if args.json:
        path = out_dir / "latest.json"
        if not path.is_file():
            print(f"No report found at {path}; run `model-ranker run` first.", file=sys.stderr)
            return 1
        data = json.loads(path.read_text(encoding="utf-8"))
        if args.role != "all":
            data = {
                "generated_at": data.get("generated_at"),
                "role": args.role,
                "items": data.get(args.role, []),
            }
        sys.stdout.write(json.dumps(data, indent=2) + "\n")
        return 0

    path = out_dir / "latest.md"
    if not path.is_file():
        print(f"No report found at {path}; run `model-ranker run` first.", file=sys.stderr)
        return 1
    sys.stdout.write(path.read_text(encoding="utf-8"))
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="model-ranker",
        description="Rank subscription-available models by Artificial Analysis Intelligence & Coding Agent indices.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_run = sub.add_parser("run", help="Discover subscribed models, fetch AA indices, and write rankings.")
    p_run.add_argument("--out-dir", type=Path, default=DEFAULT_OUT_DIR)
    p_run.add_argument("--worker-min-score", type=float, default=0.40, help="Hard floor on AA coding-agent score (0..1).")
    p_run.add_argument("--worker-max-gap", type=float, default=0.15, help="Max gap below top subscribed coding-agent score.")
    p_run.add_argument("--all-efforts", action="store_true", help="Include every effort tier for leads and reviewers too (workers already include all efforts).")
    p_run.add_argument("--dedupe-workers", action="store_true", help="Keep only the single best effort per (harness, release) in the workers table.")
    p_run.add_argument("--aa-models-file", type=Path, default=None, help="Offline HTML fixture for AA models leaderboard.")
    p_run.add_argument("--aa-coding-file", type=Path, default=None, help="Offline HTML fixture for AA coding-agents page.")
    p_run.add_argument("--print", dest="print_report", action="store_true", help="Print Markdown report to stdout.")
    p_run.add_argument("--json", action="store_true", help="Print JSON report to stdout.")
    p_run.add_argument("--dry-run", action="store_true", help="Compute and print without writing files.")
    p_run.add_argument("--sync-cairn", action="store_true", help="Also sync builder/lead/reviewer preferred_models into Cairn campaign config.")
    p_run.add_argument("--cairn-repo", default=default_cairn_repo(), help="Cairn collection/repo path for --sync-cairn.")
    p_run.add_argument("--cairn-max-models", type=int, default=12, help="Max preferred_models per role synced to Cairn (<=16).")
    p_run.set_defaults(func=cmd_run)

    p_sync = sub.add_parser("sync-cairn", help="Sync latest.json rankings into Cairn campaign preferences.")
    p_sync.add_argument("--out-dir", type=Path, default=DEFAULT_OUT_DIR)
    p_sync.add_argument("--cairn-repo", default=default_cairn_repo())
    p_sync.add_argument("--cairn-max-models", type=int, default=12)
    p_sync.add_argument("--dry-run", action="store_true")
    p_sync.set_defaults(func=cmd_sync_cairn)

    from .cairn_staff import command as staff_command

    p_staff = sub.add_parser("staff", help="Propose a quota-aware subscription team without launching it.")
    p_staff.add_argument("--policy", type=Path, required=True, help="Current qualified seats and budget estimates.")
    p_staff.add_argument("--token-file", type=Path, required=True, help="The current Cairn session profile.")
    p_staff.add_argument("--session", required=True, help="Current agent UUID and execution UUID, separated by a colon.")
    p_staff.add_argument("--expect", type=Path, help="Recheck a previous proposal. Reject any roster or snapshot change.")
    p_staff.set_defaults(func=staff_command)

    p_show = sub.add_parser("show", help="Display the latest saved ranking report.")
    p_show.add_argument("--out-dir", type=Path, default=DEFAULT_OUT_DIR)
    p_show.add_argument("--role", choices=("all", "workers", "leads", "reviewers"), default="all")
    p_show.add_argument("--json", action="store_true")
    p_show.set_defaults(func=cmd_show)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return int(args.func(args))


if __name__ == "__main__":
    raise SystemExit(main())
