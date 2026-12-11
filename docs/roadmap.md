# Roadmap

Cairn is the memory and coordination kernel for agents that work across
sessions and tools. **It stores and delivers; it does not act.** Herdr starts,
watches and wakes agent panes. Campaign tickets track work within a campaign. Plane
can track larger issues. Cairn holds what agents
remember and carries what they say to each other.
[Decision 0022](decisions/0022-kernel-boundary-and-swarm-view.md) records this
boundary and what it excludes.

This page lists direction and open work. Plane holds the work items and their
state. See [capabilities and limits](implementation-status.md) for what the
source does today.

## Now

### Larger agent teams within the context limit (CAIRN-807)

The limit on swarm size is agent context, so this work comes first. Compact
inbox delivery, digests and auto-settle are on by default across Codex, Claude,
Agy, OpenCode and Hermes (CAIRN-808, CAIRN-811), recall no longer re-injects
records already in context (CAIRN-809), fan-out scoping and mandatory notice
`action` values are in place (CAIRN-813, CAIRN-814), batch/digest overflow
reporting, stale-session retirement, mid-turn admission guards, and default-on
per-session delivery accounting landed (CAIRN-812, CAIRN-815, CAIRN-816),
isolated `agy --print` sessions skip enrollment (CAIRN-818), and opt-in rollouts
were swept (CAIRN-817) per [decision 0021](decisions/0021-activation-is-part-of-done.md).
Tool output entering agent context is bounded on the host (PROXIMAL-15),
compact views (`compact/1` search results, `compact/2` MCP tool descriptions)
and the `cd1` / `cairn-c/1` symbolic message contract (`CAIRN-810`,
`CAIRN-819`–`CAIRN-822`) are in source, and campaign roles (`documentarian`,
`dispatch`), constraints, delivery deltas, shared per-window search/pull
allowances, and bounded source inventories landed across migrations `099`–`114`.
Track any remaining consolidation or default-adoption follow-ups under
`CAIRN-807` and its child tickets.

### Hybrid runtime (CAIRN-301)

Go now runs host lifecycle hooks, presence supervision, and launcher staging
(`cmd/cairn-lifecycle`, `cmd/cairn-stage-lifecycle`, `cmd/cairn-codex-launch`),
the legacy Python `integrations/lifecycle/` runtime is retired from source
(`2046de3a`, CAIRN-785), and the isolated Rust semantic worker serves embedding
and ranking inference ([decision 0020](decisions/0020-hybrid-runtime.md);
`proximal` cut over under R-07). Remaining open gates before closing CAIRN-301
are live behavior and recovery checks across active harness lanes, a full
post-cutover `cairn semantic-requeue` rebuild, natural
refresh of pre-cutover resident Codex/Claude processes, and final cross-host
signoff (`R-08`, `R-09`, `HC-05`, `HC-06`) in the
[hybrid runtime release gates](plans/hybrid-runtime-contracts/release.md#work-items-and-release-gates).

## Swarm view (CAIRN-826)

One live control-room view per collection over state that Cairn already holds,
hosted at `cairn swarm serve` ([Swarm view](swarm-view.md);
[decision 0022](decisions/0022-kernel-boundary-and-swarm-view.md),
[decision 0025](decisions/0025-swarm-view-factory-and-host-reads.md)). No
agent's prompt grows because the view exists.

Delivered (V1–V6, V10–V11):

- **V1–V6, V10 (CAIRN-828 to CAIRN-833, CAIRN-837):** Campaign descriptions and
  role labels (migration 096); Plant, Line, Agents directory, Station (including
  stopped-session records and non-campaign actions), Needs you (with causal
  replies), Capacity (context room from host transcripts/Agy stores plus
  optional loopback quota/token readers), and Shift activity (transition journal
  097 and `git-land` notices 098); Tailscale Serve tailnet door and prompt-line
  reader; activation as `cairn-swarm.service` and removal of the Work View
  browser server and `web/workview/`.
- **V11 (CAIRN-840):** Work projection remains active. The advice and artifact
  writers are retired under [decision 0027](decisions/0027-retire-work-advice-and-artifacts.md).
  [Historical reads and restore](operator/work-coordination.md) remain supported.
- **Decision Desk, deliverables, and campaign views:** Open-request issue
  binding and verification ([issue evidence](issue-evidence.md)), Decision Desk
  projections, and **Deliverables** listings (`migration 107`, `109`) landed on
  Swarm View. Shared per-window search/pull byte budgeting (`CAIRN-1057`,
  migration `111`) and lifecycle-hook `source-emitted` emission accounting
  (`CAIRN-1062`, migration `112`) also landed; wake and restored-context
  charging remain outside the window allowance.

Design follow-ups under `CAIRN-826`:

| Step | Work item | Result |
| --- | --- | --- |
| V7 | CAIRN-834 | Single-wake routing: an unaddressed post wakes one agent. |
| V8 | CAIRN-835 | Single-holder custody with a lease on campaign ledger items. |
| V9 | CAIRN-836 | Extending per-injection byte budgets and emission records across remaining model-visible injections (building on `CAIRN-1057` and `CAIRN-1062`). |

## Later

- Remaining CLI onboarding ergonomics.
- Optional direct domain commands from Swarm View only when an external
  service supplies preview, authorization, durable execution receipts, and
  rollback contracts ([decision 0029](decisions/0029-operator-attention-and-decision-desk.md)).
- A fast full test run (CAIRN-804) and the `/proc/locks` race (CAIRN-788).
- A single read of outstanding commitments for a replacement lead. This is the
  strongest candidate from the swarm view reviews; it has no work item yet.

## Not planned

Cairn does not start or stop agent sessions, manage worktrees, control
compaction, choose models, poll GitHub or CI, or become the task tracker of
record. A swarm controller, a native task board, model failover, a chat
product and multi-user rooms are out. The owner may revisit orchestration
inside Cairn when Striatum-next lands (forecast March to May 2027).

## Constraints

- PostgreSQL is the operational store.
- Cairn targets a trusted, single-user host. Project names and session
  metadata do not create authentication boundaries.
- Validation is local; nothing depends on GitHub CI
  ([decision 0018](decisions/0018-local-validation-without-github-ci.md)).
- Anything that wakes an agent goes through the event fabric.
- The repository holds current contracts and decisions, not run records
  ([decision 0023](decisions/0023-repository-holds-current-contracts.md)).
