# Native session inbox delivery

Use native inbox delivery to send a request or notice to an agent's existing
conversation. The adapter adds the message at a supported turn boundary, and
Cairn retains delivery attempts so the sender can inspect what happened.

Adapters use the conversation's Cairn UUID and current execution through its
configured profile. They do not create separate session credentials. For a
first coordination workflow, see [session coordination](guides/session-coordination.md).
This reference describes admission, recovery, and client-specific behavior.

For the explicit same-delivery task-source and memory binding, see
[recall on an admitted inbox request](inbox-recall.md). It is disabled by default.
For optional compact notice and response handling, see [compact native inbox](compact-inbox.md).

## Boundaries and ownership

Enable with `scripts/install-agent-coordination.py --native-delivery` after
installing matching `cairn` and `cairn-lifecycle` builds. The installer needs
`cairn-lifecycle` beside the selected `cairn` executable or on `PATH`, and its
hooks and presence watcher run that executable; see
[agent session setup](agent-sessions.md). Each account
home keeps its own binding; agents keep their conversation UUIDs across resume.

- Codex and Claude receive context at their start/prompt hooks. A request arriving
  while busy can trigger one Stop continuation.
- Agy receives context at PreInvocation. A fully idle Stop can continue once to
  handle a queued message. It does not interrupt background work. A top-level
  Agy conversation is woken when idle by typing the wake prompt into its
  terminal. When Agy was started through `cairn-term-launch`, the watcher does
  that through the launcher's private socket and needs no terminal
  multiplexer; see [Terminal wake launcher](#terminal-wake-launcher). A
  session started without the launcher falls back to its Herdr pane, and has
  no idle wake outside Herdr. An Agy subagent
  runs as a further conversation inside its parent's process. It registers as
  its own session, but it runs only when its parent messages it, and Herdr
  identifies the pane only with the parent. The watcher therefore reports
  "Agy subagent conversation inside <parent>'s process" with
  `native_transport_unavailable` instead of `terminal_target_missing`, and never
  wakes it. Its deliveries wait for its next parent-initiated turn. Its own
  self-drain also needs such a turn.
- A finished Agy subagent leaves presence. The shared process would otherwise keep
  it online as an inbox target. The watcher reads Agy's own state: the parent's
  registry `brain/<parent>/.system_generated/subagents/<id>.json` must name the
  conversation, and the parent must be a registered conversation in the same
  process, including a registration that is ending or retired. The subagent is
  finished when that record is `SUBAGENT_STATE_KILLED`,
  or when it is `SUBAGENT_STATE_ALIVE`, Agy's last hook was a fully idle Stop, its
  `transcript.jsonl` ends with a completed `PLANNER_RESPONSE`, both the response
  and the transcript's modification time are at least one hour old, and no
  message waits in its `messages/undelivered`. A conversation stays online while
  it has a local inbox intent, attempt, or journal, or an organic claim or
  advance intent (`organic_claim_intent` or `organic_advance_intent`). The store
  also defers the leave while the inbox has a pending or leased delivery or an
  unfinished native or wake attempt. When retirement succeeds, the watcher records
  `ending_reason` `agy_subagent_finished` and `ending_evidence`. A later
  parent-initiated turn can register the conversation again. An explicit
  delivery to an already stopped inbox can stay pending until a later turn or
  operator expiry with `cairn stopped-inbox-expire`.
- OpenCode receives context before the first model step of its next turn.
  When its `TurnEnd` returns an inbox reminder, the OpenCode 2 plugin adds it
  as a message that continues the same execution, like a blocking Claude Stop
  hook. Hermes receives context before its next turn. Hermes's post-turn
  callback reconciles existing handling; it does not start another turn.

The host delivers at most one inbox item during a native turn/Stop continuation.
A [notice digest or bounded notice batch](compact-inbox.md) is the exception:
one digest turn can carry several held notices, and a batch can hand over up to
three notices in one turn through explicit `advance` commands. Further messages
wait for the next supported boundary. With `--idle-wakeup`
enabled at installation, the presence watcher can create that boundary by
prompting an eligible idle Herdr conversation with pending inbox work.
Installation verifies Herdr's native integration in that account home and
installs it through the installed `herdr` CLI when needed; see
[native presence adapters](agent-sessions.md). See
[terminal wake target conditions](delivery-health.md#terminal-wake-target-conditions)
for the pane and process checks, focused-pane deferral and the conditions the
watcher reports. Codex processes with an explicit native Unix listener use
their native app-server queue instead, preserving the TUI draft. Claude uses
its configured native channel; Hermes uses its native queue endpoint. The
OpenCode 2 plugin has no idle-wake endpoint, so an idle OpenCode session waits
for its next turn. These harnesses never fall back to terminal
input when a native endpoint is missing. The native hook still owns the claim.

Hermes has three cases, and the Cairn plugin's queue endpoint serves all of
them from the process that runs the plugin:

- **Standalone CLI.** When the plugin runs in an interactive CLI process, the
  queue puts the wake into that REPL's own input queue, only for the CLI's
  current session.
- **Gateway messaging session.** When the plugin runs in a gateway, the queue
  admits a wake only into a session whose own latest turn bound a Telegram or
  Signal route. Cairn checks the exact session again before admission, and a
  wake left behind by a route reset fails closed.
- **Gateway CLI session.** A CLI attached to a gateway runs as a LOCAL session
  with no messaging route, and Hermes moves queued LOCAL automation to a
  compressed or reset successor, so the plugin refuses a Cairn wake there.
  The session waits for its next turn, where the TurnStart hook adds pending
  work as ordinary context for that exact session.

An unbound TUI or Desktop session does not stay idle between turns. The plugin
sends TurnEnd only for the `cli` platform or a bound messaging route, so these
sessions end each turn with SessionEnd, and their next TurnStart starts their
presence again. The rest of this section covers CLI sessions.

Cairn recognises an unbound CLI session in two ways:

- A canonical LOCAL session ID, `local-` followed by 64 lowercase hex digits.
  The ID records where the session began, not where it runs now: `/handoff`
  keeps the same ID when it moves the conversation onto a Telegram or Signal
  route, which then takes native wakes. So the shape never stops the watcher
  from asking the queue. It only lets TurnStart deliver ordinary context
  before any watcher attempt.
- The plugin's definite refusal, given before it records or admits anything:
  exactly `SESSION_NOT_FOUND: gateway session has no authorized bound messaging
  route`. The watcher keeps it in session state as `hermes_unsupported`: agent,
  execution, process ID, start time, boot ID and native session ID. It covers
  only that exact session and execution, and it stops further watcher
  attempts there. A compressed successor has an ordinary timestamped ID, so it
  is asked once again.

The refusal can be transient: a messaging turn that starts while the gateway
is not accepting injections binds no route. The record therefore lasts only
until the session's next TurnStart. After that hook has decided its own
delivery, it drops the record and stamps a new turn marker, so the watcher
asks again after a turn that may have bound a route. A refusal for a wake
prepared before that TurnStart is not recorded, but its never-sent marker is
still removed. The watcher waits up to 5 seconds for the session lock to
record a refusal. If the lock stays held, it logs that the refusal was not
recorded and keeps the marker; it never resends.

For these sessions the watcher reports `native_transport_unavailable` with the
reason "Hermes session has no bound messaging route; delivery waits for its
next turn". Other Hermes queue results keep their handling:

- An uncertain submission is retained and never resent.
- A retained Hermes wake marker of any status for the same agent execution
  still owns admission, so ordinary delivery never duplicates it. This holds
  even when the queue endpoint is gone or idle wakeups are now disabled, and
  includes a marker written by an older Cairn. Existing custody and a bound
  wake are checked first.
- A session mismatch or a missing endpoint is not recorded.

The Cairn Hermes plugin discards the output of its turn-end hook, so a Hermes
TurnEnd never claims fresh inbox work. The next TurnStart delivers it.
Sessions without an enabled host capability wait for another
boundary. Native delivery never starts a fresh worker to consume a conversation's inbox.

### Waiting-work cue during long turns

A busy conversation cannot see its inbox until its turn ends, so requests could
wait silently behind one long turn. Claude and Codex bindings therefore also
install a `PostToolUse` hook that cues when work is waiting. Where the harness
has a proven display-only channel, the cue is owner-facing status only — for
example "Cairn inbox: 1 request, 6 notices waiting for agent-12 (delivers at
next turn boundary)" — rendered for the owner and kept out of model history,
recall, and compaction input. The support matrix is deliberately proof-based:
Claude (top-level hook `systemMessage`, the user-warning field memory capture
already uses) is display-only. OpenCode 2 runs the Cairn plugin in its server,
which has no owner-only display, so OpenCode uses the model-context cue.
Codex's hook schema accepts `systemMessage`, but no loopback run has yet proven
Codex keeps it out of model `response_item` history and compaction, so Codex —
like Agy and Hermes, which have no proven display channel — keeps the
model-context cue below until that proof exists. Display text is sanitized (terminal escape
sequences and control characters stripped, bounded length) and carries no
model instructions, drain commands, or UUIDs. Set `"display_only_cues": false`
in the binding config or `CAIRN_DISPLAY_ONLY_CUES=0` to restore the
model-context cue on display harnesses. Subagent tool events (an `agent_id`,
`agent_type`, or `parent_session_id` marker) emit no cue, so a child's waiting
work never renders on a parent surface. No actionable delivery depends on the
display channel: identity banners, inbox deliveries, `Stop` reminders, and
wake packs stay on `additionalContext` / `decision: block` paths.

On the model-context fallback the cue adds one short line of context, with a
reminder to end the turn at a safe point so the items can arrive. That cue
also names this session's exact self-drain command (`cairn inbox
next` with the profile token path and this session's agent and execution UUIDs):
if native delivery has not delivered for about 10 minutes, the agent may drain
its own inbox one item at a time using the session-bound wrapper below. The
model still learns its agent and execution UUIDs from the once-per-epoch
identity banner, so display-only cues do not hide the self-drain route.
Claiming another session's inbox, registering again,
replaying failed or held deliveries, and starting a parallel consumer for an
attempt the hook already supplied are not part of self-draining. The automatic
wake prompt says the same: "Do not register again, claim another session's inbox,
or launch a replacement conversation." Every recognizer, including the memory
engine's `taskless_notification`, accepts this wording and the earlier one
("Do not register, manually claim an inbox, ..."). A wake queued before the
change therefore still binds and is still classified as a wake.

The supported wrapper is `cairn-lifecycle coordination inbox drain --config
BINDING --agent-id A --execution-id E [--lease-seconds N]`, where `BINDING` is
the installed binding file (by default
`$HOME/.local/share/cairn/coordination/bindings/NAME.json`). The cue names the
exact command with this hook's binding path. On a host that uses
[staged lifecycle generations](operator/lifecycle-staging.md), the cue prints
a checked launcher path in place of `cairn-lifecycle coordination`; run the
command exactly as printed. The usage banner still says
`coordination.py inbox drain`; it is the same Go command. It refuses
(`NOT_THIS_SESSION`) unless the binding's state holds that exact live, registered
agent and execution. It also refuses (`NATIVE_ACTIVE`) while a native intent or
attempt exists. Otherwise it claims one item with `event-next` under a manual
lease of 900 seconds by default (`--lease-seconds` accepts 60 to 3600). The
store returns nothing while any native attempt or wake hold
exists, and native acquisition waits for a live manual lease, so the two routes
never hold one item at once. The wrapper writes an owner-only
`cairn.session-inbox/1` context with `route: drain` and prints the exact read,
completion, acknowledgement, reply and renew argv. Completion and reply go through
the same journaled `inbox` helper as native context, with stable request UUIDs.
The host does not replay drain journals: rerun the same command to retry an
uncertain outcome, and run drain again for the next item.

A session with the Cairn messaging MCP tools can drain the same way: `cairn_inbox`
claims one delivery from its own session inbox, `cairn_complete` records a
request's result and replies, `cairn_ack` settles a notice or response, and
`cairn_renew` extends the lease. These tools apply the same one-item rule and
the same store holds, but they do not run the binding's `NOT_THIS_SESSION` and
`NATIVE_ACTIVE` checks or its journal. When the host has supplied a
`cairn.session-inbox/1` context, use that context's arguments instead. See the
[MCP tool reference](reference/mcp-tools.md#session-messaging-opt-in).

The OpenCode 2 plugin asks for the cue before the model step that follows a
tool step and stores it as hidden context ahead of that step. It leaves tool
results unchanged and does not submit a user prompt or claim work.

A drain can finish handling while a protected Codex wake marker still refers
to that delivery. If later work remains pending while the original session is
idle, inspect [retained wake reconciliation](delivery-health.md#reconcile-a-completed-retained-wake).
Successful handling alone does not prove that the host's retained marker was
reconciled.

The cue is a hint, not delivery:

- At each supported tool boundary the hook makes one `session-inbox-pending`
  lookup for this busy existing-session execution, so a request that arrives
  after the watcher's last refresh shows at the next tool boundary rather than
  after the watcher's next 30-second cycle. The call counts what native
  delivery would hand this execution later (requests, notices, responses and
  the highest eligible position; counts cover the newest 100). It is the existing
  read-only,
  authenticated operation: it returns no senders, sources or bodies and claims,
  leases, acknowledges, renews, wakes, heartbeats, releases or cancels nothing,
  and the hook never replaces the session. Idle sessions keep the ordinary wake
  path and are not counted.
- The lookup is optional and bounded. It has a 0.5-second deadline inside the
  hook's own limit (2 seconds in Claude/Codex, 1 second for OpenCode's cue
  hook). The hook takes no presence lock, so it never waits behind
  the watcher, and it does not write presence state. It checks the process,
  execution, account, workspace opt-outs (`.cairn-no-memory`,
  `.cairn-no-coordination`; see [privacy markers](#privacy-markers-and-hook-admission)),
  lifecycle-child and wake-context guards before
  asking, and again confirms afterwards that the execution did not change
  while the lookup ran and rechecks workspace opt-outs before emission. Fresh
  workers, idle or ending sessions, lifecycle
  children and other harnesses are never looked up.
- A failed, refused or malformed fresh lookup omits the cue and leaves tool
  output and the last valid deduplication marker unchanged. It never falls back
  to watcher counts: an older cached backlog could repeat an already-cued arrival
  after a successful lookup observed a reduction. Presence refresh is unchanged.
- A cue appears only for new arrivals: waiting work whose newest position or
  total count exceeds what the last lookup observed. An unchanged or
  shrinking backlog does not repeat, and the baseline follows a fresh lookup
  down so later arrivals compare against what was actually waiting. The API
  counts the newest 100 eligible deliveries, so a newer eligible arrival changes
  the position even with a saturated backlog. Counts describe this bounded sample,
  not the entire backlog or claim order; delivery still claims oldest first.
  `truncated` means at least 100, including exactly 100. The position is a
  current-set hint, not a durable arrival cursor: it can decrease when the newest
  item leaves, and an older item becoming eligible again need not change a
  saturated summary.
- One tool callback per conversation looks up at a time. Concurrent callbacks
  (parallel Claude/Codex tool hooks) skip
  their lookup instead of queueing, so one arrival yields one cue; the skipped
  callbacks' own output is untouched, and the next boundary observes anything
  newer.

An arrival is cued at the next tool boundary only if that boundary's lookup
succeeds. A turn with no further tool calls gets no cue, and the cue is
consumed when emitted: if the host drops the hook output after the hook
returns, the same arrival is not cued again. OpenCode asks once per model step
that follows a tool step, however many tools that step ran. Lookup failures add
nothing.
Token accounting with `scripts/audit_model_overhead.py` counts only model
request records, so a session whose cues were display-only reports zero
recurring "Cairn inbox:" bytes — the measured-session check for this channel.
The audit scans `~/.codex` and `~/.claude` by default. Use repeatable
`--codex-home` or `--claude-home` options to replace the corresponding
default. Use `--manifest` alone for a fixed set of log paths.
Updating the plugin file does not change instances already loaded into a running
OpenCode server; restart it before relying on this cue.
The cue does not clear an earlier submitted or uncertain channel wake, or prove
that waiting work was delivered or completed. Tests exercise the hook and the
plugin against disposable fixtures only; a live next-tool-call demonstration
followed by ordinary delivery in Claude, Codex and OpenCode remains separate
deployment evidence.

### Claude channel activation and selection

Claude Code admits channel notifications only from servers named on its launcher
flags (`--dangerously-load-development-channels=server:cairn-events`, or
`--channels` naming that server); registering `cairn-events` in `.claude.json`
alone is ignored. Use the `=` form in launchers and aliases: the flag accepts
several values, so with a space it also consumes a following positional prompt
as a channel entry and Claude exits with "entries must be tagged". The watcher therefore detects activation per process: it reads
the live Claude process's command line from `/proc`, rechecks its identity, and
keeps the binding's `claude_channel_dir` only for a process launched with the
configured server (`claude_channel_server`, default `cairn-events`). A process
launched without the flag retains ordinary turn-boundary delivery and receives
no channel wake, so enabling `claude_channel_dir` for an account never suppresses
delivery to conversations that cannot receive channel wakes. Detection follows
the process, so a resumed conversation is re-evaluated with its new launch.

The bridge serves only the legacy MCP handshake: if a server offers the
sessionless MCP protocol revision (`2026-07-28`), Claude Code negotiates it and
skips unsolicited channel notifications ("Channel notifications skipped:
connection negotiated a modern protocol revision with no unsolicited notification
path"). The bridge therefore answers `server/discover` with "method not found",
so Claude falls back to `initialize`, and the bridge publishes its registry only
after `notifications/initialized`. To check a session, look in Claude's
`mcp-logs-cairn-events` log for `"protocolEra":"legacy"` and "Channel
notifications registered".

A binding may still set an optional `claude_channel_sessions` list of native
conversation IDs. With the list present, a conversation must be listed *and*
channel-enabled to use the channel; an empty list selects none. Without the
list, detection alone governs. The selector requires an absolute, nonempty
`claude_channel_dir`. Channel-eligible conversations refuse ordinary
owner-prompt/Stop inbox claims even while the bridge is unavailable; they wait
for the bridge rather than admitting work on an unrelated prompt. Neither
detection nor the list changes authorization, the binding name, the Cairn agent
UUID or the inbox consumer. Preserve the account's original configuration
environment when resuming: default Claude uses `~/.claude.json`; an explicit
`CLAUDE_CONFIG_DIR` uses that directory's `.claude.json`.

After a prior attempt settles, an exact fresh Claude channel wake can admit the
next delivery even if the prior Stop was missed or belonged to another prompt.
Active request ownership and joined-prompt rejection still apply; this does not
permit resending an unobserved submitted or uncertain wake.

When a delivery is ready for an idle conversation but no wake transport exists,
the watcher logs one line per delivery and reason to the presence journal,
naming the agent, native conversation, process ID and cause: an unflagged Claude
launch, an unlisted conversation, a binding without `claude_channel_dir`, a
missing bridge registry, a missing Codex/OpenCode/Hermes queue endpoint, or a
prior wake for the same delivery still submitted or uncertain. The record is
kept in session state so a 30-second cycle does not repeat it; a new delivery
or changed reason logs again, and an emptied inbox clears it.

Migration 048 adds an optional exact delivery and native turn pair to native
claims. The explicit Codex Unix-listener route uses it: only the matching queued
wake prompt can acquire the indicated delivery. An ordinary owner prompt does
not consume pending inbox work on that route. If readiness changed before the
wake runs, the claim stays empty instead of acquiring another delivery. Retrying
that poll cannot change its delivery or turn, including after an API restart.
Another turn cannot receive or finish the retained context. The context and
operator review expose the selected `native_turn_id`; raw prompts are not stored.
Other native routes retain their existing boundary behavior. A recorded turn
ID pins delivery identity only; it does NOT establish exclusive request
ownership, and interactive cancellation remains unsupported unless an adapter
attests exclusive single-request turn ownership. OpenCode's opt-in
`--opencode-cancel-trial` mode (off by default) needed the OpenCode 1 plugin;
the OpenCode 2 plugin does not provide it. See
[request controls](request-controls.md).

One unfinished native attempt owns the session inbox. A normal inbox consumer
cannot claim another item while that hold exists. Fresh-worker claims reject
existing-session inboxes. Native acquisition also waits for a live manual lease
or wake hold to finish. The registered execution cannot be replaced until its
native attempt is reconciled.

Requests, responses and notices all reach the conversation. Responses/notices
are read and explicitly acknowledged; they do not recursively launch workers
or require reply messages.

## Source and completion

The adapter writes an owner-only `cairn.session-inbox/1` context file containing
agent/execution IDs, attempt/delivery/event/lease IDs, sender, event kind, exact
source reference, read command/input, completion and acknowledgement arguments,
the coordination state directory, and the journaled `commands` and
`request_ids`. For a request it also contains `response` and `finish_reply`
arguments. When the event declares them, it copies the structured message header
and fields such as `summary`, `action` and `task_deadline`. An attempt bound to
a native turn adds `native_turn_id`.
It contains token-file locations, never credential values or copied transcripts.

Dedicated one-off assignments should use the
[task-scoped remember-and-publish recipe](agent-event-fabric.md#dedicated-assignment-sources-and-search-scope).
The task label limits ordinary search discovery, not exact History access. A
recipient with a different search task still reads the supplied source version;
it must not broaden or rewrite that source's scope to make it searchable. Current
privacy, repository and forgetting checks remain in force. Reusable guidance can
remain repository-scoped. This convention neither rescopes existing records nor
changes native source references or completion defaults.

The agent reads the selected source using the supplied command and JSON input.
For a request, run `finish_reply` with a concise selected result on stdin. It
journals the completion and the reply together, records the result and handling
in one transaction, then publishes the reply bound to that result; the context's
own instructions name it first. The separate `completion` and `response` argv
remain: `completion` records the result and handling, and `response` publishes
the reply after you append `--version RESULT_VERSION RESULT_RECORD_UUID` from
completion's result. The supplied `response` argv preserves the native UUID, a
stable publication request ID, recipient, causation and any existing correlation
ID. Reply publication remains explicit. The supplied argv preserves the sender,
recipient, causation and correlation needed to consume the request's
[closure reservation](closure-reservations.md). A reply that still qualifies
for that reservation is exempt from fresh-work capacity under an enforced
[admission policy](event-admission.md). A closed reservation or elapsed deadline
makes the reply ordinary work; the supplied argv does not bypass those checks.
For a response/notice, `acknowledgement` records handling without creating another
request. New contexts bind both completion and reply to the configured collection with
`--repo`. Replies carry a fixed single-line summary that the recipient recorded
a result. The complete result text stays in the referenced version, including
when it exceeds 280 UTF-8 bytes. Existing contexts and journals retain the
arguments issued for their attempts.
Completion request UUIDs remain stable after an uncertain response.
Handling is a report; neither zero exit nor acknowledgment proves task success.

The context's `completion`, `acknowledgement`, and (for a request) `response`
and `finish_reply` argv run the lifecycle helper's `inbox` command,
`cairn-lifecycle coordination inbox --context PATH` followed by `complete`,
`ack`, `respond` or `finish-reply`. On a staged host the argv starts with the
checked launcher instead; run it as supplied. The usage banner of this command
still says `coordination.py inbox`. The context supplies no `settle` argv
and the `inbox` command rejects `settle`; compact `notice` and `response`
handles use the separate `cairn-inbox settle <handle> <disposition> [--code ...]`
command ([compact native inbox](compact-inbox.md)), which validates the handle
and disposition before running the same `inbox --context ... ack` path.
The `inbox` command builds the exact Cairn command from the context's
`commands` and `request_ids`, so the agent chooses only which command to run,
its stdin, and a reply's `--version`. Lock acquisition and subprocess send
timeouts are separate (there is no composite end-to-end deadline): `inbox`
waits up to 30 seconds for the journal lock and applies a 30-second timeout per
send subprocess, so a `finish-reply` invocation that sends both
`completion` and `response` uses a separate 30-second timeout for each send
(while background watcher flushing uses a non-blocking journal lock and a
10-second timeout per send). For a request, `finish-reply` journals both
`completion` and the `finish_reply` intent before sending either, then binds
`response` to the committed completion's exact `{record_id, version}` result.
Before anything leaves the host, the helper writes an owner-only intent file,
`STATE_DIR/intents/ATTEMPT.json` (mode 0600, fsynced). It holds the command,
request UUID and stdin body; token values are never stored. It then records the
outcome:

- `committed`, with the response;
- `refused`, for a refusal that proves nothing committed (for example
  `HOLD_RELEASED`, `STALE_SESSION`, `REQUEST_CANCELLED`);
- `pending`, when the outcome is uncertain (transport failure, timeout or an
  unknown status).

Running an ordinary `complete`, `ack` or `respond` command again with the same
input still sends the recorded request UUID through the authenticated API
(recording `replay_code` on an already-settled slot), so a restore fence or
replaced execution is refused by the store rather than masked by a local copy;
`finish-reply` re-sends `completion` only when `completion` is still `pending`
or lacks a committed `{record_id, version}` reference, and otherwise reuses
that committed completion reference while sending `response`. A different body
or command for the same attempt is refused locally with `IDEMPOTENCY_CONFLICT`.

Intent files are not removed when the attempt is reconciled, so a refused
result is never silently discarded. The owner can read it there.

The watcher renews the 90-second delivery lease while its native process lives.
An API outage can expire the lease, but the durable hold prevents another
consumer from replaying work. The adapter does not interrupt the user's native
process. A stale lease refuses completion and requires review after the turn or
process ends.

## End and recovery

A turn that ends without explicit completion becomes failed. Confirmed process
exit has the same conservative outcome for unfinished work. The host does not
automatically replay an attempt that may have produced effects. Completed
deliveries retain their result when the host releases the hold.

End intent is persisted before API calls. The watcher retries it instead of
reviving a finished gateway turn when the API recovers. It stops presence before
reconciling an uncertain claim on process/session end, preventing delayed claims
from committing afterward. Empty polls are durable too: retrying a lost empty
response cannot claim a message that arrived later.

The explicit recovery commands in this section are modes of
`cairn-lifecycle coordination`; `cairn-lifecycle coordination --help` lists
them and their flags. The usage banner still says `coordination.py`; it is the
same Go command. `BINDING` is the installed binding file. On a staged host the
checked launcher accepts only `hook`, `inbox` and `watch` and refuses these
modes, so run them with the selected `cairn-lifecycle` executable and the
binding file that the hook command names. Do not run a `coordination.py` or
other Python file left in a coordination root by an earlier installation: that
engine is retired and must not act on current state. Rerunning
`scripts/install-agent-coordination.py` removes the retired engine files from
its coordination root; renamed backup copies stay in place and must not be run
either.

A Claude channel wake can be claimed and then refused before its bridge grant (for example a
failed required search). Once the native client observes the hook's exit 2, it blocks that prompt;
there is no native `Stop`, and later prompts own different turns (`NATIVE_TURN_MISMATCH`). The hook settles that attempt itself as
`turn_ended`, which the store records as `processing_failed` with no automatic replay.

Under the trusted-host contract, a Claude attempt is owned by the native prompt that claimed it
(`claude-channel:<prompt_id>`), and the store's `turn_ended` means that owning turn ended without
completion. The refusing hook is that prompt's own `UserPromptSubmit`. It records settlement before
returning exit 2, so this is not an atomic transaction with the native client's observation of the
refusal. A crash in that interval can leave a context-free native prompt after the attempt is recorded
as failed. Settlement alone therefore does not prove that the model never saw the prompt. No `Stop`
is recorded or fabricated, no other turn ends the attempt, and failure never causes automatic replay.

It settles only when the claim belongs to exactly this unjoined, active refused prompt, no tool was
observed, the attempt's command journal holds nothing but the claim, and the bridge's own ledger and its
initialization marker exist and, read under the bridge's session lock, contain no grant for the attempt,
delivery or prompt. Any doubt (a grant, a missing, busy or unreadable ledger, a joined owner prompt, an
observed tool, or any other journal content) keeps the existing hold and records only
`wake_refusal_diagnostic` (phase, origin, error and cause class, identities, grant state, settlement).
When a grant is present, `grant_kind` separates inbox delivery evidence (`inbox_delivery`) from
ordinary memory context emitted into the same prompt (`ordinary_context`) and required-only wake
output (`unadmitted_wake`); every kind keeps the hold.

A bound Claude channel wake is refused before any claim when its native prompt cannot be a fresh
request boundary. The hook keeps a bounded set of prompt ids it has seen, which survives
`Stop`, so an earlier prompt id that reappears is a join, not a fresh prompt. It also reads the
bridge ledger under the bridge's session lock: any grant for that native prompt (ordinary context,
an earlier inbox delivery or required-only output), or an unreadable ledger, refuses the wake. A busy
ledger is left to the bridge's own refusal. In both cases the wake marker is cleared and the delivery
stays pending for a later idle cycle on a fresh prompt. Nothing is claimed, read, charged or deleted;
the hook records `wake_preclaim_refusal` (phase `before_claim`, reason `seen_prompt` or `ledger_grant`,
grant state and kind, delivery and prompt), which is not inbox delivery evidence.

A bound Claude channel wake can also be vetoed before `handle` runs, when the inbox activation
decision is unavailable (for example a busy bridge lock, `BlockingIOError`). Only the exact channel
rendering of this session's submitted or uncertain wake writes an owner-only
`cairn.preadmission-wake-refusal/1` receipt under `wake-refusals/`. The receipt names the wake, the
owner process and the native prompt. Nothing is claimed. The watcher's next idle cycle reconciles the
receipt and clears the retained wake marker, so a fresh wake can follow. It does this only when all of
these are true:

- the store shows the delivery `pending` with zero attempts;
- readiness still selects it;
- the bridge ledger, read under its lock, has no grant for the delivery or the prompt;
- the conversation has no inbox intent, attempt, result policy, close or active prompt.

The conversation's journal index must also hold no uncertain journal: a `pending` completion or
response slot, an unreadable journal, or a malformed index keeps the marker. Earlier attempts whose
agent never ran a journaled command (no intent file), or whose commands all settled (`committed` or
`refused`), do not. Such entries can stay indexed indefinitely while a later command or reply is still
possible, and they hold no delivery. The reconciliation reads journals only. It does not replay or
remove them.

Unrelated attempts' journal entries do not establish progress on this refused attempt.
Recovery checks this attempt's own command journal; it does not discard unrelated unused entries,
pending commands, or late-response obligations. The existing journal flush still processes those
obligations independently.

### Claude daemon-managed background sessions

Claude Code's background daemon (`claude daemon run`) supervises `bg-pty-host` and
`bg-spare` processes and re-execs each conversation worker directly from
`~/.local/share/claude/versions/<version>`. Its short name is therefore a version
number, not `claude`. Hooks resolve their owner as the nearest ancestor that is
named in `process_names`, or whose executable lies in a native Claude versions
directory (`process_exe_dirs`, defaulting to `~/.local/share/claude/versions` for
Claude), and that is not a daemon, pty host or spare. A hook that finds only
supervisors refuses rather than binding the daemon. A conversation
that an earlier engine bound to its daemon is rebound to its worker on the
worker's next hook; existing holds are kept.

A daemon-managed worker claims nothing at `SessionStart`: a resumed background
session has no turn or `Stop` to own the claim. Its next real prompt is the
delivery boundary. The watcher records "daemon-managed background Claude session
has no wake transport" (`native_transport_unavailable`) instead of attempting a
wake. A start claim already stranded on the daemon can be settled with
`cairn-lifecycle coordination recover-daemon-start-claim --config BINDING
--native-session-id S --attempt-id A`. Add `--check-only` first. The command
requires all of the following:

- the state is bound to the live daemon;
- the attempt is untouched: no native turn, tools, journal, close or active prompt;
- exactly one live worker resumes this conversation's transcript under that daemon;
- the transcript records no turn at or after the claim, only known metadata
  records after its last timestamped record.

It settles `turn_ended` (`processing_failed`, no replay) and rebinds the session to
the worker.

A refusal held that way can be settled later only from that host-written record:
`cairn-lifecycle coordination recover-refused-wake --config BINDING --native-session-id S
--attempt-id A --native-turn-id T`. It repeats every check, decides before writing, and sends
nothing to the native session. A caller-written statement is not proof of a historical refusal.

An attempt stuck before this repair has no host record. It can be settled only from Claude Code's own
operational records, using `cairn-lifecycle coordination recover-native-refused-wake --config BINDING
--native-session-id S --attempt-id A --enqueue-record OFF:LEN:SHA --dequeue-record OFF:LEN:SHA
--refusal-record OFF:LEN:SHA`.
- **Which file it reads:** the session file is derived from the trusted binding's `config_home`, the held
  state's workspace and the session ID, never from the caller. It is opened without following symlinks,
  and only the three pinned byte ranges are read.
- **What it requires** (any other shape is refused):
  - one contiguous enqueue, dequeue and refusal sequence;
  - an enqueue whose content is exactly this session's channel wake for the held delivery;
  - a `system`/`informational` warning with `preventContinuation`, whose content is exactly "UserPromptSubmit
    operation blocked by hook", then this binding's hook command, then the post-claim bridge refusal message,
    then that same wake;
  - timestamps that bracket the delivery's single claim attempt.
- **How the attempt is joined:** the records do not name the native prompt UUID. So the attempt's own
  host-recorded owner is used, joined by the exact delivery, identities, command and chronology above.
- **What it still checks:** every settlement check applies (no grant, no tools, no journal progress, the
  owning prompt not active). It decides before writing.

For a Codex post-claim hook refusal, the host diagnostic alone does not establish that the native
turn ended. Use `cairn-lifecycle coordination recover-codex-refused-wake --config BINDING
--native-session-id S --attempt-id A --start-record OFF:LEN:SHA --context-record OFF:LEN:SHA
--end-record OFF:LEN:SHA`.
Add `--check-only` to validate without changing state or contacting the store. This recovery requires:

- the exact host-recorded hook refusal, matching held attempt, delivery, session and native turn;
- a live owner process holding exactly one matching rollout under its configured `sessions` directory;
- three contiguous, hash-pinned native records: a queued root `task_started`, its `turn_context`, and
  `task_complete` with no last message, bracketing the claim and refusal within the hook timeout;
- an initialized bridge ledger with no grant, no joined prompt, no observed tools and no command
  journal progress beyond the claim.

Bridges write their empty ledger and marker under the session lock before the required lookup,
so a later refusal leaves an initialized ledger naming no grant. An attempt refused by an earlier
bridge at that lookup has neither file. This explicit recovery, and not the watcher's automatic
settlement, treats that case as absent only when the recorded diagnostic shows `recall_phase`
`required_search` with grant `not_checked`, neither file exists under the bridge's lock, and the
same directory's Codex turn ledger records the bridge's activation for this native turn without a
turn grant. One file without the other, any other phase or a missing activation record still
refuses. The result records `grant_evidence: pre_grant_refusal_without_ledger`; recovery never
creates either file.

Only those bounded native records are read; their bodies are not retained in coordination state.
Unknown record shapes, changed files or identities, and missing evidence refuse recovery before any
write. A successful recovery reconciles `turn_ended`; the delivery is failed, never acknowledged as
handled or automatically replayed. Store failure retains the ended-turn proof for the watcher's existing
reconciliation retry. This command is explicit recovery, not an automatic Codex refusal detector.
Post-claim diagnostics retain allowlisted cause codes and reasons when available, never raw error text.

Newly recorded bridge refusals can also include `refusal_stage` and `refusal_reason`.
The stage names the operation reached; a reason names an explicit validation guard.
An unexpected exception keeps a known stage with reason `unknown`. Neither exception
text nor its class is used to infer a guard. The finite stage/reason pairs are defined
by `copyInboxRefusalDetails` in `internal/lifecycle/coordination/recovery.go`; the same filter
applies when retaining the diagnostic and exposing the held-attempt observation.
These fields are diagnostic metadata, not authentication, delivery evidence or a
reason to retry failed work. Older records without them remain unknown; the fields
do not establish the cause of a historical refusal.

Budget guards may retain `configured_budget_bytes`, `budget_bytes`,
`prior_charge_bytes` and `native_allowance_bytes` from the existing decision.
Only actual nonnegative integers are retained: the configuration, remaining budget
and native allowance are bounded by 9500 bytes. Prior charges allow the existing
conservative wire conversion: twice the 65536-byte Codex ledger limit plus its
serialized hook-envelope framing. Booleans, strings, floats and out-of-range
values are omitted, never coerced or clamped. A negative remaining budget is omitted;
the guard and prior/configured charges still describe the refusal. Missing fields
do not mean zero. No prompts, source bodies, paths, exception messages or API payloads
are added to the diagnostic. Diagnostic/reporting failure cannot turn the existing
refusal into success or authorize settlement, a new claim, completion or replay.

Automatic discovery of those three locators scans the live owner's whole captured
rollout snapshot, including histories larger than 16 or 64 MiB. It retains only
three matching locators and reads at most 65537 bytes at a time. Proof records
must fit the existing 65536-byte record limit; unrelated malformed or oversized
physical lines are skipped, with oversized lines discarded in bounded pieces.
Exactly three matching parseable, bounded records must be adjacent across the
whole snapshot: a duplicate earlier in the history also prevents recovery.
This is uniqueness among eligible records, not a guarantee about arbitrary
oversized or undecodable data.

Discovery has a one-second cooperative monotonic budget and no whole-file size
ceiling. Deadline exhaustion, a partial final line, changed size/timestamps/inode
or owner, or incomplete proof leaves the result unknown and preserves the hold.
The existing `active_or_unproven`/`awaiting_codex_turn_end` diagnostic includes
that unknown outcome; it does not prove the native turn is still active. Checks
between bounded reads/parses do not interrupt a stalled filesystem operation or
promise a hard one-second wall-clock limit. Exact-record proof, grant, tools,
journal and no-replay settlement checks still apply after discovery.

A Codex queue turn can also end on a provider error after it received inbox context. For example,
`task_complete` can carry `error.codex_error_info: usage_limit_exceeded` with no last agent message.
Such a turn runs no `Stop` hook. The process stays alive and the watcher keeps renewing the lease, so
the hold never settles, and later owner turns meet `NATIVE_TURN_MISMATCH`. Settle it
explicitly with `cairn-lifecycle coordination recover-codex-ended-turn --config BINDING
--native-session-id S --attempt-id A --start-record OFF:LEN:SHA --end-record OFF:LEN:SHA`. Add `--check-only` first; it
changes nothing. The command requires all of the following:

- the held attempt and intent name this native turn, with no close, cancellation or recorded turn end;
- a live owner holding exactly one rollout under its configured `sessions` directory;
- a forced `thread/read` reporting `systemError` or `idle`, not `active`;
- pinned records: a queue-triggered `task_started` for the turn, and a `task_complete` for it with no
  last agent message and an allowlisted-shape `codex_error_info`;
- a contiguous span between those records holding only bookkeeping and input: turn context, world
  state, user and developer messages, the user-message item and token counts. Any tool call,
  assistant output or unknown record refuses;
- no later rollout record naming the turn;
- chronology that brackets the claim.

Settlement then follows the `Stop` path: it replays the attempt's journal and reconciles
`delivery_completed` if a completion committed, otherwise `turn_ended` (`processing_failed`). The proof
is kept as `codex_ended_turn` in host state. Nothing is replayed or reissued, and a store failure
leaves `inbox_turn_ended` for the watcher's existing retry.

A provider error can also end an ordinary Codex turn and leave the thread in `systemError` with busy
presence and no held attempt. The watcher reads the latest `task_complete` of the live owner's open
rollout (bounded tail, pinned by offset, length and SHA-256) and records its decision in host state as
`codex_error_wake`:

- `persistent`: `usage_limit_exceeded`, auth, request, HTTP 4xx (including 429) and unknown kinds keep
  the suppression above;
- `transient`: `server_overloaded`, `internal_server_error`, HTTP 5xx and stream-connection kinds allow
  one normal idle wake at least 5 minutes after the error, then 10, 20 and 40 minutes after each later
  wake, capped at 60 minutes; a woken turn that fails again keeps its place in that backoff;
- `held` or `unverified`: a held attempt, queued native items, a later `task_started`, or a missing or
  unpinnable record keep the suppression. Held work is never replayed.

A later quota reset does not clear a persistent native error by itself. Pending deliveries remain in
that session's inbox and visible in `coordination-review`; the watcher neither claims nor replays them.
After provider access returns, the owner session can start a new turn or drain its own inbox using the
existing session token and UUIDs. A tool-boundary waiting-work cue requires another supported tool
callback, so the errored turn alone cannot emit one after it ends.

When a wake is allowed behind busy presence, the watcher first corrects presence to idle, because the
pinned record shows the native turn has ended. It also clears the errored turn's per-turn delivery
latch, which only `Stop` would have cleared; otherwise the woken turn's hook admits no work. It then
issues the normal wake.

Restore invalidates old executions and leases while retaining native holds.
The base profile can reconcile an obsolete execution's own attempt after a
confirmed end. It cannot use that attempt to finish a newer execution. A new
registration resumes the conversation only after reconciliation.

### Journaled commands settle first

Before any reconciliation, and before `agent-leave`, the host replays each
`pending` intent with its identical argv and stdin (using a non-blocking
journal-lock attempt and a 10-second send timeout per command). This happens at
Stop or idle, in the watcher's cycle, and in presence finish. If the lock is
busy or an outcome is still uncertain, the host reconciles nothing and keeps
the hold, the local state and any `ending` marker. It retries on the next hook
or watcher cycle. A turn that ends during a partition is remembered
(`inbox_turn_ended`). After the replay settles, it is reconciled as
`turn_ended`.

Journals outlive their attempt. Each context adds its attempt to the
conversation's persisted `inbox_journals` list before the agent can act. For
example, the watcher may commit a completion and reconcile the attempt while the
agent is still running; a reply the agent journals afterwards is still replayed
under its original execution and request UUID. It is never re-claimed or
rebuilt. Replay happens in every watcher cycle and hook, whether or not an
attempt is active. An entry leaves the list once nothing in its journal is
pending and no reply can follow. Presence finish does not leave while any
journal of the execution is uncertain.

A saved reconciliation request keeps its UUID and reason until the store
answers. Only a definitive `DELIVERY_ACTIVE` refusal, which proves nothing
committed, lets a different reason use a new UUID. A retried `turn_ended` that
had already committed therefore never turns into a `delivery_completed` that
conflicts forever.

### Late completion under the same hold

A native lease lasts 90 seconds, and a partition can outlast it. The hold does
not lapse with the lease. While the conversation's own unfinished attempt
still holds the delivery, `complete` and `ack` under its session accept the
exact lease it was claimed with, even after the lease has expired. The
following must also be true:

- the execution is current and has not left;
- the database generation is current (restore fence);
- no cancellation is pending;
- the task deadline has not passed.

The result records `late: true` in delivery JSON, `event-status` and operator
review. Renewal after expiry is still refused with `STALE_LEASE`. The watcher
marks the attempt `lease_lapsed` and stops renewing instead of failing every
cycle. Once the hold has closed without completion (`turn_ended`,
`process_exited` or an operator release), completion is refused with
`HOLD_RELEASED`. A confirmed cancellation keeps its existing `STALE_LEASE`.
Ordinary (non-native) leases keep the plain `STALE_LEASE` rule, because another
consumer may own an expired ordinary lease.

What recovery cannot do:

- It cannot recover a result that no command journaled. If the agent never
  ran completion, the ended turn fails the delivery as before.
- When the agent runs standalone `completion` without journaling `response` or
  `finish-reply`, a reply exists only after the agent runs `response` with the
  completion's result version. If the host or agent stops after completion
  commits but before `response` is journaled, the requester sees `handled` with
  the result reference through `event-status`, but no reply is published. By
  contrast, `finish_reply` (`finish-reply`) journals both `completion` and the
  selected reply intent before completion can commit, so watcher reconciliation
  can recover the committed completion reference, bind that already-selected
  reply intent to `{record_id, version}`, and send `response` without replaying
  task work.
- A host that never returns needs the operator's `native-hold-release`
  ([operator recovery](event-recovery.md)).
- Reconnection of the transport is automatic; replay of work never is.

### Native host operations

```sh
cairn agent --token-file EXISTING_TOKEN session-inbox-claim < claim.json
cairn agent --token-file EXISTING_TOKEN session-inbox-reconcile < end.json
```

`claim.json` contains `request_id` and `session: {agent_id, execution_id}`.
Use a new request UUID for each new poll and retain it for retries, including
empty polls. `end.json` adds `attempt_id` and a reason: `delivery_completed`,
`turn_ended` or `process_exited`. Interactive cancellation cleanup uses
`cancel_confirmed` or `exclusivity_revoked`; see
[native interactive cancellation](request-controls.md#native-interactive-cancellation-keep-off-by-default).
These are trusted host observations, not new
authentication or execution attestation. A profile can reconcile only its own
registered session/attempt association. Collection and hosted/local restrictions
continue to apply. A same-reason retry of a closed attempt returns its retained
result; a different closure reason returns `VERSION_CONFLICT`.

Tests use disposable PostgreSQL and the real API/CLI. Native Codex and Claude
fixtures verify busy arrival, Stop continuation, source reading and explicit
completion through their installed execution tools. Native OpenCode and Hermes
fixtures verify next-turn handling. An opt-in Agy test uses its existing account
and a real model.

Current Codex fixtures interpret supported tool-result wrappers through
[`native_tool_results.py`](../scripts/native_tool_results.py). Source confirmation
requires a successful structured reply with the selected record, version and
exact body. Settlement confirmation requires a successful handled reply with
the matching delivery or compact handle and attempt count. The fixtures also
read Store state independently to verify the exact delivery and its attempts.
Diagnostic classifications remain bounded metadata; they do not alone establish
successful source reading or settlement.

The Codex fixtures drive the app-server through one module,
`scripts/codex_app_server_session.py`. It owns request matching, deadlines,
interrupt, resume and the rule that a turn is done only when its matching
`turn/completed` arrived and, when asked, its Stop-hook marker landed with exit
zero (`turn/completed` can arrive before Codex's Stop command hook exits). It
also owns the one refusal vocabulary: queue refusals classify by code, resume
refusals by pinned message prefix, and every class is a member of the set the
queue trace validator accepts. Fixtures attach it to the installer's RPC
closure or spawn a stdio app-server with it.
Its `FakeAppServer` adapter speaks the same JSON-RPC subset, so these ordering
rules are tested offline (`scripts/test_codex_app_server_session.py`). The
installed delivery client is separate: the presence watcher queues Codex wakes
through the Go client in `internal/lifecycle/wake/codex.go`.

## Privacy markers and hook admission

One package, `internal/lifecycle/admission` (`admission.Decide`), decides
whether any lifecycle hook runs: the environment guards, the account home, the
event vocabulary, the session identity shape, the native workspace and the
privacy walk. The memory engine,
the coordination hook and the bound inbox recall binding consume that one
decision instead of keeping their own copies. The marker rule is:

- `.cairn-no-memory` or `.cairn-no-coordination` in the working directory or
  any directory above it excludes coordination (presence, inbox delivery, the
  waiting-work cue) and bound inbox recall.
- `.cairn-no-memory` in the working directory, in an explicit `project_path`
  (Hermes and OpenCode may pass one), or in any directory above either excludes
  the memory engine and bound inbox recall.
- `.cairn-no-coordination` never silences the independent memory hook, and a
  marker in an explicit `project_path` does not stop presence registration for
  the working directory.

`CAIRN_LIFECYCLE_DISABLED=1` and `CAIRN_LIFECYCLE_CHILD=1` stop every hook.
`CAIRN_COORDINATION_DISABLED=1` and `CAIRN_WATCHER_IGNORE=1` stop coordination
and bound inbox recall only.
`CAIRN_WAKE_CONTEXT` stops coordination and bound inbox recall unless the named
wake context is accepted, in which case the fresh worker's coordination hook runs
even under the lifecycle-child guard. Hooks installed for one account home skip
when another account's merged configuration invokes them. Memory requires each
harness's own session identity shape (UUIDs for Claude and Codex, `ses_…` for
OpenCode, printable labels for Hermes); coordination accepts any printable
native conversation ID within the API byte limit.

### Missing native workspace

Coordination also requires the native workspace to be an existing absolute
directory. The workspace is the hook event's `cwd`, or for Agy the first
`workspacePaths` entry. When it is missing, relative or not a directory (for
example, a removed worktree), admission refuses the hook before any session or
inbox work. The hook exits 1 and writes this line to stderr:

```text
Cairn coordination: INVALID_HOST: native workspace must be an existing absolute directory; session presence unavailable
```

The refused hook registers nothing, refreshes no context, claims nothing and
writes no inbox context. A wake already submitted for a pending delivery (for
example a Claude channel wake) stays retained, so the watcher does not send it
again; that delivery waits. To recover, continue the conversation from an existing
directory, for example by recreating the directory or resuming from another
one. While the workspace is unavailable, the session can still
[drain its own inbox](#waiting-work-cue-during-long-turns) one item at a time.

## The native session record

Each conversation's host state is one owner-only `cairn.native-session/1`
file under the coordination state directory, keyed by binding and native
session ID. `NativeSession` in `internal/lifecycle/coordination/session.go`
owns the record's attempt-lifecycle transitions: `AdmitInbox` (intend one claim
for this execution's slot and recover it), `Recover` (replay a saved batch
handoff, then claim), `RefreshAttempt`, `Renew`, `MarkTurnEnded`, `Release`
(reconcile under one saved close, then clear), `EndTurn` (name
`delivery_completed` only when the journal proves it), `Settle` (record a
recovery proof, end the owning turn, reconcile, and record `turn_ended`,
the store's close reason, or `turn_ended_pending`) and `Retire`. The
coordination hook, the watcher, the recovery CLI and the transcript-proof
verifiers all go through those transitions. The remaining presence and wake
keys (`agent`, `process`, `idle_wake`, `wake_refusal`, `native_health`,
`active_prompt` and the OpenCode cancel bookkeeping) are still written directly
by their owners.

## Terminal wake launcher

Agy has no native route for queueing a prompt to an idle session; the terminal
is the only way in. `cairn-term-launch` (Go, `cmd/cairn-term-launch`, built by
`make build` and shipped with release archives) runs the agent on a
pseudo-terminal that it owns and relays the user's terminal to it. Put it behind
the agent command:

```sh
#!/bin/sh
exec /path/to/cairn-term-launch -- /path/to/real/agy "$@"
```

- It listens on `$XDG_RUNTIME_DIR/cairn-term-PID.sock`, or
  `/tmp/cairn-term-<uid>/cairn-term-PID.sock` when `XDG_RUNTIME_DIR` is unset
  (mode 0600, private directory required), and passes the path to the agent as
  `CAIRN_TERMINAL_WAKE_SOCKET`.
- The watcher reads that variable from the session process. It accepts the
  socket only when it belongs to the same user and its listening process is an
  ancestor of the session process, then asks whether the terminal is free, and
  submits the wake prompt as text followed by a separate Enter (bracketed
  paste when the agent enabled it).
- The launcher refuses while the user has typed input that is not submitted,
  or typed within the last three seconds. The watcher records that as
  `terminal_target_focused` and tries again later. A failure after the prompt
  was sent is `WAKE_UNCERTAIN` and is never resent automatically.
- The wake record and its binding to the woken turn are the same as for the
  Herdr route; only the `target` differs (`launcher_socket`, `launcher_pid`).
- When stdin or stdout is not a terminal (print mode, pipes) it execs the
  agent unchanged.
