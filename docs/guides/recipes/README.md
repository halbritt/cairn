# Cross-client recipes

These recipes walk through two multi-client workflows using Cairn's manual
practice setup ([quickstart](../../quickstart.md)) and disposable state.

| Recipe | Clients and mode | Negative case exercised | Runnable script |
| --- | --- | --- | --- |
| [Claude Code decision to fresh Codex recall](claude-decision-to-codex-recall.md) | Memory-only (`compact/2`, no `--messaging`) | Wrong-collection `--repo` failure (`AUTHORITY_DENIED` and isolated empty collection) | [01-decision-recall.sh](../../../examples/recipes/01-decision-recall.sh) |
| [Claude Code implementer to independent Codex reviewer](claude-implementer-to-codex-reviewer.md) | Session messaging (`--messaging`) + externally prepared worktrees | Stale-revision commit mismatch and a seeded failing test caught at pinned SHA | [02-worktree-review.sh](../../../examples/recipes/02-worktree-review.sh) |

## What the scripts verify vs. pending live qualification

Each runnable script under `examples/recipes/` starts a disposable PostgreSQL
cluster and `cairn serve` under `$HOME/.cache`, generates the client MCP
configurations, drives the exact CLI and stdio JSON-RPC MCP operations, tests the
negative and retry paths, and removes all owned temporary state on exit.

Scripted runs do not start real Claude Code or Codex model sessions and do not
modify `$HOME/.claude` or `$HOME/.codex`. Live model-backed qualification
remains pending for separate lead assignment against the completed client
configuration, native-proof, and packaged-install work (`C01`, `C02`, `C16`,
`A09`).
