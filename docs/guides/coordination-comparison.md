# Compare agent coordination approaches

A reviewer checks a specific commit without changing it. If the reply disappears, can you recover the review? If the worker crashes, what runs again? The answers depend on who runs the worker and which records survive.

The source revisions examined here are Cairn (`2ba22fa7`), LangGraph (`288f4046d7` with `langgraph` `1.3.3`, `langgraph-checkpoint` `4.3.2`, `langgraph-checkpoint-sqlite` `3.2.0`, `langgraph-checkpoint-postgres` `3.3.0`), and Ruflo (`c509778f9c` with root `claude-flow` `3.87.0` declaring `@claude-flow/codex` `3.0.8` in `package.json:73`, workspace `v3/@claude-flow/codex/package.json:3` at `3.0.10`).

## At a glance

| Dimension | Shell / `tmux` | LangGraph (`288f4046d7`) | Ruflo (`c509778f9c`) | Cairn (`2ba22fa7`) |
| --- | --- | --- | --- | --- |
| Execution owner | User or wrapper script | Python `Pregel` runtime (`invoke` / `stream`) | Coordinator (`DualModeOrchestrator` spawns `claude -p` / `codex exec`) | Your client or host launcher |
| Default state | Pane buffers under ordinary settings | No top-level checkpointer by default | Process-local worker and message maps. Workers are prompted to save summaries separately | PostgreSQL holds deliveries and saved results |
| Persistence options | Scripted result files and locks | Process-local `InMemorySaver`, file-backed `SqliteSaver` or `PostgresSaver` | Shared notes through the memory CLI. Check the CLI version and database path | Store requires `pgvector`. Semantic workers and wake supervisors are optional |
| Isolation and identity | OS account and working directory per pane | Local nodes share the Python process | SDK defaults to no worktree or preflight. CLI automation requires preflight and enables configurable worktree isolation by default | Token per principal and collection. Caller manages worktrees |
| Required runtime | POSIX shell (`bash`) + `tmux` | Python `>=3.11`, `langgraph` packages and optional database | Node `>=20.0.0`, installed `claude`/`codex` CLIs (worker prompt asks for `npx ruflo@latest`) | Go binary + PostgreSQL 16+ with `pgvector` + Unix socket/tokens |
| Harness coupling | Terminal text I/O | Python SDK / runnables | Headless `claude` / `codex`, `.claude/` & `.codex/` configs | CLI, Unix-socket HTTP API, and standard MCP |

## Equivalent review faults across approaches

Use the same read-only review and commit ID in each case. First assume the review finished but its reply was lost. Then assume the worker crashed before saving a result.

### Shell / `tmux`

- **Lost reply.** Look for a result file keyed by the request and commit. A wrapper can publish the complete file with a same-directory rename. Without a saved result, a closed pipe leaves completion uncertain.
- **Worker crash.** Inspect any remaining pane, log and partial output before rerunning. With ordinary `tmux` settings the pane and its scrollback disappear when the pane process exits. Redirect output to a file if you need it later.
- **Overhead.** The wrapper must match terminal or pipe output to requests and prevent concurrent writers from overwriting each other.

### LangGraph (`288f4046d7`)

- **Checkpoints.** Top-level `StateGraph.compile()` defaults to `checkpointer=None`, disabling checkpointing unless a saver is supplied (`libs/langgraph/langgraph/graph/state.py:1181-1218`). Subgraphs may inherit a parent checkpointer. `InMemorySaver` stays process-local (`libs/checkpoint/langgraph/checkpoint/memory/__init__.py:48-59`), `SqliteSaver` persists only with a file-backed connection (`libs/checkpoint-sqlite/langgraph/checkpoint/sqlite/__init__.py:104-123`), and `PostgresSaver` requires separate `setup()` (`libs/checkpoint-postgres/langgraph/checkpoint/postgres/__init__.py:69-100`).
- **Lost reply.** With a checkpointer, call `get_state(config)` using the original `thread_id`. Check the saved review and pending work before repeating anything. If the result is present, return it. A fresh invocation with new input can start new work. To continue an unfinished run from an existing checkpoint, use `invoke(None, config)` (`libs/langgraph/langgraph/pregel/main.py:1480-1503` and `pregel/_loop.py:975-995`).
- **Worker crash.** A new process can recover only what survived in the saver. An unfinished node may execute again. With `sync` the graph saves changes before the next step. The default `async` writes while the next step runs. With `exit` it writes only on graph exit, so there is no intermediate crash recovery (`pregel/main.py:2827-2833`). Make external review submissions and replies idempotent using a stable request key.
- **Retries and pauses.** Within a running graph, `RetryPolicy` retries exceptions that match the policy. `GraphBubbleUp` escapes that loop. A deliberate `interrupt()` requires a checkpointer. Using `Command(resume=...)` on the same thread reruns the node from the beginning, including code before the pause (`pregel/_retry.py:641-669` and `libs/langgraph/langgraph/types.py:979-998`).
- **Overhead.** Local channel handoffs pass Python objects. The checkpoint serializer uses `ormsgpack` (`libs/checkpoint/langgraph/checkpoint/serde/jsonplus.py:106-113`). The PostgreSQL `BaseStore` has a separate `meteorjson` path (`libs/checkpoint-postgres/langgraph/store/postgres/base.py:23`).

### Ruflo (`c509778f9c`)

- **Worker state.** `DualModeOrchestrator` keeps worker results and child processes in local maps (`v3/@claude-flow/codex/src/dual-mode/orchestrator.ts:86-89,241-278`). The separate swarm message bus and issue claims also use in-memory maps. The bus clears queues and pending acknowledgments on shutdown. Its `enablePersistence` setting provides no crash replay. An acknowledgment timeout drops tracking. Delivery or callback errors can trigger a retry (`v3/@claude-flow/swarm/src/message-bus.ts:251-280,312-320,563-622` and `v3/@claude-flow/claims/src/infrastructure/index.ts:10-21`).
- **Execution.** The SDK defaults to a 300-second timeout with worktree isolation and policy preflight off. It caps captured output at 1,048,576 JavaScript string units per stream (`orchestrator.ts:106-122,257-263`). The CLI requires enabled swarm automation, forces preflight and lets you change the default worktree isolation. Its timeout ceiling defaults to 1,800 seconds (`v3/@claude-flow/codex/src/dual-mode/cli.ts:62-82,134-149` and `orchestrator.ts:693-702`). Ed25519 caller authentication is opt-in (`v3/@claude-flow/security/src/mcp-caller-identity.ts:152-156`).
- **Lost reply.** Look up `<worker-id>-result` with `memory retrieve` in the same namespace and database. Check the summary against the requested commit. The worker receives `CLAUDE_FLOW_DB_PATH` and a prompt to store its summary. A saved note cannot reconstruct the subprocess exit status or worker map (`orchestrator.ts:295-303,608-620` and `v3/@claude-flow/cli/src/commands/memory.ts:362-379,412-424`).
- **Storage path.** The prompt specifies `npx ruflo@latest`, so the runtime version can differ from the source examined here. In this checkout, `memory store` resolves the database path and calls `storeEntry`. It tries the AgentDB bridge first and can fall back to a `sql.js` database image when permitted (`commands/memory.ts:298-319` and `v3/@claude-flow/cli/src/memory/memory-initializer.ts:230-239,3186-3212,3273-3281,3345-3348`).
- **Worker crash.** A nonzero exit fails the worker. A timeout sends `SIGTERM`. With `dependencyFailure=skip`, workers whose prerequisites failed are skipped. The default `cancel` waits for the current batch to finish, then skips every unlaunched worker, including independent ones. Check which reviews actually ran before scheduling replacements (`orchestrator.ts:265-278,351-386`).

### Cairn (`2ba22fa7`)

- **Store prerequisites.** Fresh stores require PostgreSQL 16+ **with `pgvector`** even for lexical-only users, because `cairn migrate` runs all schema files including `vector` extension creation (`core/store.go:174-208`, `core/schema/056_semantic_passages.sql:3,18`). Background semantic scoring workers and wake supervisors are separate optional services ([deployment guide](../operator/deployment.md#add-optional-services)).
- **Lost reply.** [`cairn_complete`](../reference/mcp-tools.md#session-messaging-opt-in) commits the result and marks the delivery `handled` together. It then publishes a separate reply linked to the request. If publication is unconfirmed (`reply_pending: true`) after a transient error or lost receipt, retry with the same `request_id` and identical arguments. This reuses the result and the derived publication key (`mcpapi/messaging.go:698-734`).
- **Publication conflict.** On `IDEMPOTENCY_CONFLICT`, inspect the existing event with `cairn_event_status` and have the requester check their inbox for the reply. Use only the records each participant may access. Keep the original arguments and ID. Only if the requester enabled [response grouping](../response-groups.md#complete-and-reply-from-mcp) can the authorized group owner also inspect observations with `cairn response-group EVENT_UUID`. A published reply still needs requester review.
- **Worker crash.** Use [`cairn coordination-review`](../event-recovery.md#review) to distinguish `never_launched` from `may_have_executed`. Inspect prior effects and reconcile holds and retained attempts. `cairn event-reissue` requires a failed request delivery, no unfinished native or wake attempt, and explicit `accept_uncertain_effects: true`. For direct and topic requests it targets only the failed consumer. Pool requests return to their original pool (`docs/event-recovery.md:82-127`).
- **Overhead.** Cairn exchanges JSON over a private Unix-socket API and stdio MCP (`10` default memory tools, `--messaging` and `--documentarian` opt-in, [MCP overview](../mcp/overview.md)), using bounded indexes and receipt-checked pulls ([MCP tool reference](../reference/mcp-tools.md#budget-arguments)).

## When each approach fits best

- **Shell / `tmux`** fits ad hoc single-machine scripting or interactive supervision where external state databases are unneeded.
- **LangGraph** fits Python applications that coordinate nodes, retry selected exceptions and resume from checkpoints.
- **Ruflo** fits Node.js automation that launches headless Claude Code or Codex workers in batches with explicit dependencies.
- **Cairn** fits teams keeping their existing interactive or host-launched tools ([Claude Code](../mcp/claude-code.md), [Codex](../mcp/codex.md), [OpenCode](../mcp/opencode.md), [Agy and Hermes](../mcp/agy-hermes.md), [Muse](../mcp/muse.md), [Claude → Codex recipe](recipes/claude-implementer-to-codex-reviewer.md)) while backing decisions, requests, and group recovery with PostgreSQL.

## Unknowns and measurement limits

This comparison follows the pinned source. It provides no runtime comparison of latency, reliability or model token use across the four systems. Serialized bytes alone cannot establish model cost or usefulness.
