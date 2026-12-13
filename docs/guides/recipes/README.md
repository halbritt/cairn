# Cross-client recipes

These recipes walk through two multi-client workflows using Cairn's manual
practice setup ([quickstart](../../quickstart.md)), isolated client settings,
and disposable PostgreSQL state.

| Recipe | Client path and mode | Negative case exercised | Runnable local script |
| --- | --- | --- | --- |
| [Claude Code decision to fresh Codex recall](claude-decision-to-codex-recall.md) | Memory-only (`compact/2`, no `--messaging`) | Wrong-collection `--repo` failure (`AUTHORITY_DENIED` and isolated empty collection) | [01-decision-recall.sh](../../../examples/recipes/01-decision-recall.sh) |
| [Claude Code implementer to independent Codex reviewer](claude-implementer-to-codex-reviewer.md) | Session messaging (`--messaging`) + externally prepared worktrees | Stale-revision commit mismatch and a seeded failing test caught at pinned SHA | [02-worktree-review.sh](../../../examples/recipes/02-worktree-review.sh) |

## Scripted verification vs. live sessions

The scripts under `examples/recipes/` start a disposable PostgreSQL cluster and
`cairn serve` under `$HOME/.cache`, generate isolated client configurations,
exercise negative controls and idempotent retries, and clean up owned state on
exit:

- `01-decision-recall.sh` exercises config generation and **stdio JSON-RPC MCP**
  calls against `cairn mcp`.
- `02-worktree-review.sh` exercises `--messaging` config generation,
  **CLI session coordination** (`cairn agents`, `agent send`, `inbox next`,
  `complete`, `publish`, `ack`), **stdio JSON-RPC MCP** messaging checks
  (`tools/list`, `cairn_agents`, `cairn_event_status`) against `cairn mcp --messaging`,
  and isolated local Git worktrees.

Neither script launches real `claude` or `codex` model sessions or modifies
`$HOME/.claude` or `$HOME/.codex`. End-to-end qualification with live model
sessions remains separate.
