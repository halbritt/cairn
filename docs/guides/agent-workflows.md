# Use memory across sessions and agents

Use memory to carry project decisions, verified procedures, and unfinished work
into a later session. Use an inbox when a particular agent needs to receive and
answer a request.

## Resume from a shared collection

1. Configure the next client with an authorized profile for the same collection.
   Each client gets the profile and destination appropriate to its environment.
   Check the [client setup table](../shared-memory.md#connect-your-clients).
2. Search for the project and the specific task. Use the matching task and run
   labels if the handoff was scoped that narrowly. Repository-scoped decisions
   and procedures are eligible across tasks in the collection, subject to normal
   access and applicability checks.
3. Pull the relevant full sources. Compare their conditions with your current
   checkout, test configuration, and task instructions before using them.
4. If the next client sees no note, confirm its collection, task/run labels,
   destination, and search filters. A procedure saved as local cannot reach a
   hosted destination. Explicit memory tools work independently of
   [automatic recall and capture](../shared-memory.md#add-automatic-recall-and-capture).

See [memory search](memory-search.md) for receipt and pull errors.

## Verify the guidance you recover

Suppose a prior session saved a procedure for running database tests against
disposable clusters. Before running it, inspect the current test runner and
confirm which database both the runner and the CLI will use. A revision or phase
pin can require a match on declared context. Check the actual workspace as well.
See [currentness and pins](../currentness-and-replay.md).

If the note cites a source, use the evidence ID and full-object SHA-256 from its
pull result with the [evidence pull tool](../reference/mcp-tools.md#search-and-inspect)
and the original receipt and handle. The tool reads captured bytes and shares
the receipt's pull allowance. An unavailable source leaves a gap in support.
Even when the captured bytes verify, check that they support the claim and that
the underlying source still applies. See [evidence refresh](../evidence-refresh.md).

Ordinary memory remains fallible testimony, including notes with citations.
Consequential use follows the separate qualification and authority rules.
Follow your current task authorization when deciding whether to act. See the
[governed policy reference](../governed-policy.md) and
[capability boundaries](../implementation-status.md#memory).

## Leave a handoff another session can resume

Record the objective and constraints, the relevant paths or revision, the exact
checks you ran and their results, and the next step. Name unresolved questions
and any checks that remain. For example:

> Example project, database harness repair. The runner now supplies both CLI and
> test DSNs. The focused store test passed in a disposable cluster. The full
> integration suite is pending. Start by checking the test runner at the
> revision linked in the work item, then run the full suite.

Save a handoff for the scope where the next session will look for it. Include the
actual revision or work-item ID if it locates the work. Keep raw transcripts and
credentials out. If the repair establishes general guidance, save or update a
[reusable procedure](memory-capture.md) with its own verification context.

## Send a task that needs a reply

Choose a bounded task with an observable result. Save a dedicated task-scoped
assignment with the project, constraints, expected result, and requested checks.
Resolve an existing session or use a configured [worker pool](../worker-pools.md)
and publish the exact source version. The recipient reads that source before
acting. Use [session coordination](session-coordination.md) for delivery,
completion, and replies.

A completion records the recipient's report. The requester checks the actual
deliverable against the acceptance criteria. If you evaluate memory's effect on
the task, use the [use and outcome loop](../use-outcome-loop.md) to keep a
retrieval receipt and an assessment of the result distinct.
