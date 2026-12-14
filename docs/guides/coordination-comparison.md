# Compare agent coordination approaches

Choose between shell/`tmux`, LangGraph, Ruflo, and Cairn based on who spawns the agent, what survives a restart by default, and how two faults behave on a pinned read-only review task: a completed review whose reply is lost, and a worker interrupted before saving a result.

Sources inspected at exact commits: Cairn (`2ba22fa7`), LangGraph (`288f4046d7`: `langgraph` `1.3.3`, `langgraph-checkpoint` `4.3.2`, `langgraph-checkpoint-sqlite` `3.2.0`, `langgraph-checkpoint-postgres` `3.3.0`), and Ruflo (`c509778f9c`: root `claude-flow` `3.87.0` declaring `@claude-flow/codex` `3.0.8` in `package.json:73`, workspace `v3/@claude-flow/codex/package.json:3` at `3.0.10`).

## At a glance

| Dimension | Shell / `tmux` | LangGraph (`288f4046d7`) | Ruflo (`c509778f9c`) | Cairn (`2ba22fa7`) |
| --- | --- | --- | --- | --- |
| Execution owner | User or wrapper script | Python `Pregel` runtime (`invoke` / `stream`) | Coordinator (`DualModeOrchestrator` spawns `claude -p` / `codex exec`) | Your client or host launcher |
| Default state | Ephemeral pane buffers | `checkpointer=None` for top-level graphs; in-memory single run | Swarm bus & claims in `Map`s (`enablePersistence` unused); headless CLI defaults to SQLite/RVF memory | PostgreSQL 16+ store always active |
| Optional persistence | User-written JSON / lock files | `InMemorySaver` (process-local), file-backed `SqliteSaver`, `PostgresSaver` (needs `setup()`) | `DatabaseProvider` (`rvf`, `better-sqlite3`, `sql.js`, `json`) for memory CLI only | Semantic worker, scheduler, and wake supervisors are optional (`pgvector` required in store) |
| Isolation & identity | OS user & manual `cwd` per pane | Single Python process shared by nodes | SDK: `worktreeIsolation`/`policyPreflight` `false`; CLI: `true` after enabling automation; caller auth opt-in | Authenticated token per principal/collection; worktrees left to caller |
| Required runtime | POSIX shell (`bash`) + `tmux` | Python `>=3.11`, `langgraph` packages; optional DB | Node `>=20.0.0`, installed `claude`/`codex` CLIs (`orchestrator` invokes `npx ruflo@latest`) | Go binary + PostgreSQL 16+ with `pgvector` + Unix socket/tokens |
| Harness coupling | Terminal text I/O | Python SDK / runnables | Headless `claude` / `codex`, `.claude/` & `.codex/` configs | CLI, Unix-socket HTTP API, and standard MCP |

## Equivalent review faults across approaches

Assume an orchestrator sends a pinned read-only commit review. Consider **(A) lost reply/receipt** after the reviewer finishes and **(B) worker crash** before producing a result.

### Shell / `tmux`

- **Lost reply/receipt:** Without custom correlation IDs and atomic result/reply files (`mktemp` + rename), a dropped pipe or closed pane leaves the requester unsure whether review finished; retrying risks repeating the review or overwriting output.
- **Interrupted worker:** Pane scrollback disappears on pane exit unless redirected to files; recovery requires manually inspecting panes or re-running the task.
- **Boundary & cost:** Exchanges unstructured terminal text over pipes or PTY buffers; setup requires explicit shell/`tmux` scripting to avoid collisions.

### LangGraph (`288f4046d7`)

- **Defaults vs. persistence:** Top-level `StateGraph.compile()` defaults to `checkpointer=None`, disabling checkpointing unless a saver is supplied (`libs/langgraph/langgraph/graph/state.py:1181-1218`; subgraphs may inherit a parent checkpointer). `InMemorySaver` stays process-local (`libs/checkpoint/langgraph/checkpoint/memory/__init__.py:48-59`), `SqliteSaver` persists only with a file-backed connection (`libs/checkpoint-sqlite/langgraph/checkpoint/sqlite/__init__.py:104-123`), and `PostgresSaver` requires separate `setup()` (`libs/checkpoint-postgres/langgraph/checkpoint/postgres/__init__.py:69-100`).
- **Lost reply/receipt:** With a durable saver and `thread_id`, checkpoints record completed super-steps (`JsonPlusSerializer` uses `ormsgpack` for checkpoints, `libs/checkpoint/langgraph/checkpoint/serde/jsonplus.py:106-113`; `meteorjson` is used on separate `BaseStore` paths, `libs/checkpoint-postgres/langgraph/store/postgres/base.py:23`, while in-process Pregel channel handoffs pass Python objects without serializing). However, `durability` defaults to `"async"`, writing checkpoints concurrently while the next step runs, so only `"sync"` flushes before stepping ahead (`libs/langgraph/langgraph/pregel/main.py:2827-2833`).
- **Interrupted worker:** Opt-in `RetryPolicy` retries transient node errors (`max_attempts=3`, `initial_interval=0.5`, `backoff_factor=2.0`, `libs/langgraph/langgraph/graph/state.py:279,387`, `libs/langgraph/langgraph/types.py:497-516`). `interrupt()` raises `GraphInterrupt` to pause cleanly, and a later `Command(resume=...)` on the same `thread_id` restarts only that interrupted node from its start (`types.py:979-998,1110-1121`, `libs/langgraph/langgraph/pregel/_loop.py:1063-1069`).

### Ruflo (`c509778f9c`)

- **Component split & defaults:** Swarm messaging (`MessageBus`) and issue claims (`InMemoryClaimRepository`, `WorkStealingService`) hold state in `Map`s; `MessageBusConfig.enablePersistence` is stored in config but has no storage or crash-replay implementation, and `shutdown()` clears queues and pending acks (`v3/@claude-flow/swarm/src/message-bus.ts:251-280,312-320`, `v3/@claude-flow/claims/src/infrastructure/index.ts:10-21`). Ack timeouts drop tracking (`message-bus.ts:582-586`), and `retryAttempts` retries only subscriber callback errors (`563-622`). Separate CLI/dual-mode memory uses `DatabaseProvider` (`rvf`, `better-sqlite3`, `sql.js`, `json`), warning if `sql.js` persistence cannot confirm disk flush (`v3/@claude-flow/memory/src/database-provider.ts:153-185`, `v3/@claude-flow/cli/src/commands/memory.ts:298-350`), which does not persist the swarm bus or rebuild in-flight worker state.
- **SDK vs. CLI headless path:** `new DualModeOrchestrator(...)` defaults to `300000` ms timeout, `worktreeIsolation: false`, `policyPreflight: false`, `dependencyFailure: 'cancel'`, and `maxOutputBytes: 1_048_576` measured as JS string length rather than UTF-8 bytes (`v3/@claude-flow/codex/src/dual-mode/orchestrator.ts:106-122,257-263`). The CLI path requires `[swarm.automation] enabled = true`, forces `policyPreflight: true`, defaults `worktreeIsolation: true` via `CodexWorktreeCoordinator`, and bounds timeouts by `agentTimeoutSeconds` (`1800` s default, `v3/@claude-flow/codex/src/dual-mode/cli.ts:62-82,134-149`, `orchestrator.ts:693-702`).
- **Lost reply/receipt:** Workers receive prompts instructing them to run `npx ruflo@latest memory store` against `CLAUDE_FLOW_DB_PATH` (`orchestrator.ts:108-112,301-303`), so MCP is not required on this path; whether shared memory holds the review note is separate from subprocess exit status (`241-278`).
- **Interrupted worker:** Subprocess timeout (`SIGTERM`) or non-zero exit marks the worker failed and skips/cancels dependents per `dependencyFailure` (`orchestrator.ts:265-278,351-374`). Ed25519 caller auth stays off unless `CLAUDE_FLOW_MCP_CALLER_AUTH=true` (`v3/@claude-flow/security/src/mcp-caller-identity.ts:152-156`).

### Cairn (`2ba22fa7`)

- **Store prerequisites:** Fresh stores require PostgreSQL 16+ **with `pgvector`** even for lexical-only users, because `cairn migrate` runs all schema files including `vector` extension creation (`core/store.go:174-208`, `core/schema/056_semantic_passages.sql:3,18`); background semantic scoring workers and wake supervisors are separate optional services ([deployment guide](../operator/deployment.md#add-optional-services)).
- **Lost reply/receipt:** [`cairn_complete`](../reference/mcp-tools.md#session-messaging-opt-in) commits only the result note and `handled` delivery state atomically (`event-complete`), then publishes a separate causal, correlated response (`event-publish`) under a derived `request_id` (`mcpapi/messaging.go:698-734`). Any failure on that reply leaves `reply_pending: true`; retrying the same `request_id` and arguments reuses the committed result without re-running work, while `IDEMPOTENCY_CONFLICT` prompts inspecting `cairn response-group EVENT_UUID` before explicit repair ([response groups](../response-groups.md#complete-and-reply-from-mcp)). Handling or reply publication stays distinct from requester acceptance.
- **Interrupted worker:** `cairn coordination-review` distinguishes `never_launched` from `may_have_executed` and reports holds/attempts without re-running completed siblings ([event recovery](../event-recovery.md#review)). After reconciling holds and setting `accept_uncertain_effects: true`, `cairn event-reissue` sends a direct/topic request only to the failed consumer or returns a pool request to its original pool (`docs/event-recovery.md:83-127`).
- **Boundary & cost:** Exchanges JSON over a private Unix-socket API and stdio MCP (`10` default memory tools; `--messaging` and `--documentarian` opt-in, [MCP overview](../mcp/overview.md)), using bounded indexes and receipt-checked pulls ([MCP tool reference](../reference/mcp-tools.md#budget-arguments)).

## When each approach fits best

- **Shell / `tmux`:** Ad-hoc single-machine scripting or interactive supervision where external state databases are unneeded.
- **LangGraph:** Python-owned applications building stateful node graphs, `RetryPolicy` retries, and `interrupt()` checkpointing in Python.
- **Ruflo:** Node.js multi-agent automation that directly spawns headless Claude Code / Codex processes with dependency DAGs and SQLite/RVF memory commands.
- **Cairn:** Keeping your own interactive or host-launched tools ([Claude Code](../mcp/claude-code.md), [Codex](../mcp/codex.md), [OpenCode](../mcp/opencode.md), [Agy and Hermes](../mcp/agy-hermes.md), [Muse](../mcp/muse.md); [Claude → Codex recipe](recipes/claude-implementer-to-codex-reviewer.md)) while backing decisions, requests, and group recovery with PostgreSQL.

## Unknowns and measurement limits

This comparison inspects source defaults and failure paths at pinned commits only; no cross-system runtime latency, reliability, or LLM token benchmark was executed here, and serialized protocol payloads do not measure model token cost or end-to-end usefulness.
