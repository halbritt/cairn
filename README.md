# Cairn

<img align="right" width="116" src="docs/images/cairn.svg" alt="A trail cairn at sunrise">

**PostgreSQL-backed memory and coordination kernel for AI coding agents.**
Coordinate Claude Code, Codex, OpenCode, Agy, Hermes, and Muse across sessions and isolated worktrees—without SDK lock-in, full-context RAG dumps, or fragile prompt wrappers.

Cairn stores and delivers; it does not take over your stack. Keep your existing CLI harnesses, git worktrees, and issue tracker while Cairn enforces versioned decisions, bounded index-and-pull retrieval, idempotent causal inboxes, and multi-role review campaigns over the CLI, an authenticated local HTTP API, and standard MCP.

[Get started](#get-started) · [Cross-client recipes](#reference-recipes) · [Why Cairn?](#why-cairn) · [Connect your agent](docs/mcp/overview.md#choose-your-client) · [Swarm View](docs/swarm-view.md) · [Documentation](docs/README.md) · [Apache 2.0](LICENSE)

In the sample `Orchard` export service below, architecture rules require UTC timestamps ending in `Z`. An implementer session requests review of commit `c7a4f7a` (and retries after an uncertain send); Cairn delivers the request once, an independent reviewer in a separate worktree catches a `+02:00` offset defect, and one causally linked verdict returns:

<img src="docs/images/coordination-demo/coordination-demo.svg" width="740" alt="Animated terminal, about 18 seconds, captured from scripted CLI roles on synthetic data. An implementer session requests a review of Orchard commit c7a4f7a through Cairn. The independent reviewer receives one request despite a retry, checks the pinned commit, and catches an offset timestamp defect. Orchard requires UTC timestamps ending in Z. 2026-07-01T21:30:00+02:00 and 2026-07-01T19:30:00Z represent the same instant, but only the second matches the required format. The implementer receives and acknowledges one changes_required reply causally linked to the request. Cairn source ed8ce4a1.">

<sub>[Plain-text transcript](docs/images/coordination-demo/transcript.txt) · [How this was recorded](docs/images/coordination-demo/README.md) — captured against a disposable Cairn PostgreSQL store using scripted CLI roles and synthetic fixture data (no live model calls).</sub>

---

## Get started

### Build from source

Run a **self-contained five-session campaign on Linux** without a model API key. Use a regular user account with Git, Make, Go 1.25+, Bash, `jq`, and [PostgreSQL 16+ with `pgvector`](docs/operator/deployment.md#choose-a-postgresql-setup):

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
bash examples/first-campaign.sh
```

[`examples/first-campaign.sh`](examples/first-campaign.sh) initializes a temporary PostgreSQL cluster and local API, saves an architectural decision, verifies exact-version retrieval, staffs a four-role campaign (`lead`, `builder`, `reviewer`, `documentarian`), compiles a cited brief, returns the result to the `chief`, and removes the temporary store on exit:

```text
Documentarian brief v1: Use UTC for export timestamps.
5. Return a scripted result and close the team.
Orchard export format
Use UTC for export timestamps.
Team closed.
```

- **Connecting from Windows?** Bridge native [Claude Code](docs/mcp/claude-code.md#install-the-native-windows-plugin) or [Codex](docs/mcp/codex.md#native-windows-plugin) to a Linux or WSL2 Cairn host over OpenSSH while keeping tokens on the host.
- **Connecting an existing client?** Use [`cairn connect`](docs/reference/connect.md) (`preview` → `apply` → `verify` → `undo`) or follow the [MCP client guides](docs/mcp/overview.md#choose-your-client).
- **Installing from a locally built archive?** Follow the [practice package quickstart](docs/quickstart.md#try-cairn-from-a-local-package) (no public binary download is published yet).
- **Deploying a persistent store?** See [deployment](docs/operator/deployment.md) and [store maintenance & backups](docs/operator/maintenance.md).

---

## Reference recipes

Start with two concrete multi-client workflows in [`docs/guides/recipes/`](docs/guides/recipes/README.md). Each pairs a step-by-step live client guide with a runnable local verification script that exercises stdio MCP, negative access controls, and disposable cleanup:

| Workflow | Harnesses & surface | Failure mode caught | Local verification script |
| --- | --- | --- | --- |
| **[Save decision in Claude Code → recall in Codex](docs/guides/recipes/claude-decision-to-codex-recall.md)** | `cairn mcp` memory profile (`compact/1` search, `compact/2` tools) | Wrong-collection `--repo` isolation (`AUTHORITY_DENIED` vs. exact version pull) | `bash examples/recipes/01-decision-recall.sh` |
| **[Implement in Claude Code → verify in Codex](docs/guides/recipes/claude-implementer-to-codex-reviewer.md)** | `cairn mcp --messaging` across separate Git worktrees | Stale commit mismatch + seeded UTC offset bug caught at pinned SHA | `bash examples/recipes/02-worktree-review.sh` |

---

## Why Cairn?

Most multi-agent setups force a choice between brittle shell glue, rewriting your workflow inside a Python graph SDK, or handing process control to a meta-harness whose state lives in memory. Cairn acts strictly as the **persistence and coordination kernel** underneath the tools you already run:

| Axis | Raw Bash / `tmux` | SDK Graphs (e.g. LangGraph) | CLI Meta-Harnesses (e.g. Ruflo) | Cairn |
| --- | --- | --- | --- | --- |
| **Execution owner** | Wrapper script | Python `Pregel` runtime (`invoke` / `stream`) | Node coordinator spawning `claude -p` / `codex exec` | **Your interactive client or host launcher** (Cairn never spawns or hijacks panes) |
| **Default durability** | Ephemeral pane scrollback & ad hoc files | `checkpointer=None` unless an explicit saver is wired | In-memory worker/message maps cleared on shutdown; prompted CLI notes | **PostgreSQL 16+ transactions** for versioned records, leases, receipts, and replies |
| **Context budget control** | Manual file / log dumps | Application-managed state objects | Full stream capture + prompted summaries | **`160 B` index pointers**, version-bound pulls, **`4 KiB` compact inbox**, **`300s` notice digests**, and [per-window byte budgets](docs/recall-window.md) |
| **Retry & overload recovery** | Manual lockfiles; lost pipe leaves state unknown | Resumed nodes re-execute from start of step | Failed batch cancels or skips unlaunched workers | **Idempotent `request_id`s**, completion reuse without re-execution, and deadlock-free [closure reservations](docs/closure-reservations.md) |
| **Harness coupling** | Terminal text I/O | Python SDK lock-in | `.claude/` & `.codex/` wrapper conventions | **Standard MCP, Unix-socket HTTP API, and CLI** across 6+ harnesses |

See [Compare agent coordination approaches](docs/guides/coordination-comparison.md) for source-pinned behavioral comparisons and fault-recovery traces.

---

## From one note to a staffed campaign

### 1. Bounded shared memory (`index` → `pull`)

A **collection** holds notes your authorized clients share. Notes are **local-only by default**; mark a note `--shareable` only when it is safe to reach a hosted model, and keep credentials or private sessions out of shared notes.

1. In one client, record an architectural decision:
   > Save a shareable decision for Orchard: export timestamps in UTC (`Z`) so rows from different time zones compare cleanly. Show the record ID and version.
2. In a fresh session (or a different harness connected to the same collection), ask without giving away the answer:
   > Which time zone format does Orchard require for exports, and why? Search Cairn and pull the exact decision record and version.

Search returns [`160`-byte previews and version-bound handles](docs/index-and-pull.md) rather than dumping full documents into your prompt. Pulls recheck current eligibility and debit a [shared context-window byte allowance](docs/recall-window.md). When a decision evolves, [revise or supersede it](docs/guides/memory-capture.md) while keeping full [version history](docs/record-history.md).

### 2. Durable requests and staffed campaigns

For a quick second opinion, [send a durable request](docs/guides/session-coordination.md) to one registered agent inbox and track its causally linked reply against the exact request version.

For larger changes requiring implementation, independent verification, and curated documentation, ask a registered **chief** session to [preview and start a campaign](docs/guides/campaign-start.md#4-preview-the-team) fenced by its roster snapshot ID:

| Campaign role | Store-enforced responsibility |
| --- | --- |
| **Lead** | Owns the plan, holds, assignments, and final acceptance decision |
| **Builder** | Implements changes and reproducible tests in its own workspace |
| **Independent reviewer** | Verifies exact candidate commits and test output in an isolated session |
| **[Documentarian](docs/guides/campaign-documentarian.md)** | Intercepts worker repository-wide memory writes as proposals ([write routing](docs/memory-write-routing.md)) and maintains one evidence-cited campaign brief |
| **[Dispatch](docs/guides/campaign-dispatch.md)** *(optional)* | Brokers operational worker traffic under a Lead mandate; completions land in `review` for Lead acceptance |

Open [Swarm View](docs/swarm-view.md) (`cairn swarm serve`) over loopback or Tailscale Serve to inspect live **Plant**, **Line**, **Station**, **Needs you**, **Capacity**, and **Memories** screens without adding a single byte to any agent's prompt.

---

## Connect your tools

Use the [CLI](docs/reference/cli.md), [local HTTP API](docs/local-api.md), or [MCP facade](docs/mcp/overview.md). Dedicated client guides cover [Claude Code](docs/mcp/claude-code.md), [Codex](docs/mcp/codex.md), [OpenCode](docs/mcp/opencode.md), [Agy and Hermes](docs/mcp/agy-hermes.md), and [Muse](docs/mcp/muse.md).

- **Skills:** Optional [Cairn and Cairn Coordinator skills](docs/day-one.md#give-your-agent-the-skills) teach agents when to search, pull, handle inboxes, and delegate work.
- **Lifecycle hooks & compact delivery:** Automatic session recall, [compact native inboxes (`4,096 B` cap, `300s` FYI digests, `action: none` auto-settle)](docs/compact-inbox.md), and [worker wakeups](docs/agent-wakeups.md) vary by client and are staged explicitly via the [lifecycle guide](docs/operator/lifecycle-staging.md).

---

## Status, limits, and contributing

Cairn is a self-hosted, untagged alpha targeting a trusted single-user Linux host with PostgreSQL 16+ (`pgvector`). See [capabilities and limits](docs/implementation-status.md) for current schema floors and client surfaces. Saved notes and inbox messages remain fallible claims: retrieval receipts and delivery acknowledgments record what Cairn exposed or settled, not independent proof of code correctness or general model quality gains.

To contribute or report an issue:

- Read the [architecture overview](docs/developer/architecture.md), [contributing guide](docs/developer/contributing.md), and [testing guide](docs/developer/testing.md).
- Run `make check` and `python3 -B scripts/verify_docs.py` locally (Cairn uses local validation rather than GitHub Actions CI). Store changes also require `make test-integration` against disposable PostgreSQL clusters.
- When [reporting a problem](https://github.com/halbritt/cairn/issues), include your OS, `./bin/cairn version`, the command run, expected vs. actual behavior, and strip all credentials, private paths, and session transcripts.

[Roadmap](docs/roadmap.md) · [Capabilities & limits](docs/implementation-status.md) · [Design decisions](docs/decisions/README.md) · [Changelog](CHANGELOG.md) · [License](LICENSE)
