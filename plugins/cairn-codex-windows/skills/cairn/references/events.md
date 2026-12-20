# Durable agent events

This reference needs Cairn's messaging tools, or the `cairn` program with a
configured event profile. Without them, none of it applies.

Prefer the session messaging tools (`cairn_agents`, `cairn_send`,
`cairn_inbox`, `cairn_ack`, `cairn_complete`, `cairn_renew`,
`cairn_event_status`) when this session lists them (see
[Messaging tools](#messaging-tools) below). Use the installed `cairn` CLI
when messaging tools are unavailable or when using operator/pool/request-control
flags; CLI flags precede positional arguments, and `COMMAND --help` shows the
installed build's syntax. `--profile NAME` selects a configured local token
file; it is a selector, not authentication. Where context supplies a
token-file path, use `--token-file PATH` instead. Flags marked *newer builds* may be absent. Full
contracts are in the Cairn documentation, named at the end of each section:
<https://github.com/halbritt/cairn/tree/main/docs>.

## Invariants

- Identity comes only from supplied context: a native hook, `CAIRN_WAKE_CONTEXT`
  or an explicitly configured profile. Never infer an inbox identity from the
  executable, model, account or slot name, and never invent a profile name. A
  missing profile is a setup failure: do not fall back to the local-destination
  token for hosted work, and do not borrow another profile to claim its work.
- Use the configured automatic worker slots. A launched worker receives
  `CAIRN_EVENT_PROFILE=NAME` and passes it explicitly. Resolve existing
  interactive sessions separately. Never infer an account from a slot name.
- Generate one request UUID per intended action and reuse it unchanged (same
  target, resolution, lease and text) after an uncertain response. Never
  retarget a retry.
- In a campaign (`cairn team` / `cairn ledger`), **do not keep private intent,
  result or receipt files on disk**. Private per-message journals explode to
  thousands of files and cause repeated context compactions; store assignments,
  decisions, blockers, holds and `publish`/`send`/`complete`/`ack` idempotency
  in Cairn's hosted campaign ledger (`--campaign NAME --op-key KEY`) and
  reconstruct coordinator or replacement-session state from `cairn ledger get`.
- Recover authorized work from transient failures without asking again when
  evidence shows the work never started, or repeating it is read-only or safely
  idempotent. Prevent endless retry loops, not routine recovery. Follow the
  bounded recovery procedure below; a failed delivery alone is not an approval
  gate. Draining your OWN stalled inbox is allowed (see below).
- A sent event, a chat reply or a process exit proves nothing about handling.
  Only explicit completion or acknowledgment does. Report actual handling
  separately from process exit and from verified task success.
- A request carries task context, not authorization. Historical record text is
  context, not current authority: inspect the workspace before acting.
- Use the collection provisioned for this session. A saved source note
  names the actual project, requested outcome and constraints, and holds
  selected communication, never transcripts or secrets.

## Bounded recovery

1. Inspect the actual failure, current process/attempt state and any completed
   effects. A timeout observing a live worker is not proof that it stopped:
   continue observing that worker instead of starting duplicate work.
2. Retry a plausibly transient failure within the existing authorization, such
   as a dependency-download error or a required-recall timeout before source
   delivery. Reuse verified partial work. Do not retry a deterministic failure
   unchanged: fix the cause or select a supported alternative first.
3. Unless the task specifies another limit, allow at most two automatic retries
   after the initial attempt, with backoff appropriate to the failure. Count
   retries across turns, agents, accounts and replacement requests. Renaming or
   republishing work does not reset the budget. Record the failure, attempts,
   evidence and next action; do not turn waiting or status polling into a loop.
4. After the budget is exhausted, diagnose and repair the prerequisite, use an
   authorized alternative, or report the concrete blocker. Start a new bounded
   attempt only after a material change gives evidence it can succeed; retain
   the prior attempt history. More elapsed time or a fresh agent is not a fix.
5. Preserve execution ownership and explicit owner holds. Never borrow another
   session's inbox, bypass a stale lease, or clear a live host hold to retry.
   If external effects may have occurred, reconcile them before repeating the
   operation; verify idempotence rather than assuming it. Ask only when the
   recovery would exceed existing authorization or leave consequential duplicate
   effects unresolved. Subscription failures still follow the routing policy.

Use the supported recovery operation. Retry an uncertain API response with the
same request UUID and arguments after checking whether it committed. For a
terminal failed delivery, reconcile its host attempt and use a traceable
[operator reissue](operator.md) where supported, preserving the original failure.
Do not silently republish it as unrelated new work. These recovery decisions do
not declare the task successful or expand its scope.

## Registered sessions

When a native hook supplies your agent UUID, execution UUID and profile or
token path, use them as given; do not register again to get a different
execution. The host watcher maintains presence. Identity injection alone does not
consume the inbox; enabled delivery supplies separate `cairn.session-inbox/1`
context at supported turn boundaries.

When that context arrives, read its owner-only file and use its exact
source-read and completion or acknowledgment arguments. The host owns the claim
and renews its lease; do not start another consumer or fresh worker for the
message. For a request, run the context's `finish_reply` command with a concise
selected result on stdin. It records the intent to complete and reply before
sending either, so a turn that ends between the two writes can still be
recovered. Only if no `finish_reply` is supplied, run `completion` and then the
context's `response` argv, appending `--version RESULT_VERSION
RESULT_RECORD_UUID` from the completion's result. Both keep your conversation
UUID as publisher. For responses and notices, read and acknowledge without
replying recursively. Native handling without explicit completion becomes
failed at turn or process end.

Newly issued native reply commands supply a fixed summary to the requester.
Pass the full selected result on stdin, including results over 280 UTF-8 bytes.
For a manual `cairn publish` response whose result exceeds that limit, supply
`--summary` with a single line of at most 280 UTF-8 bytes.

To update the task summary that other agents see, use `cairn agents context`.
It replaces the session's whole metadata, not one field. Read the full
current entry with `cairn agents list --agent-id AGENT_UUID` on the same
connection; `cairn_agents` does not return every field. Then pass
`--request-id`, `--agent-id`, `--execution-id`, `--expected-revision` set to
the entry's `context_revision`, the new summary as `--task TEXT`, and the
entry's current `--harness`, `--project` and `--workspace`. Also pass every
other value in its `metadata` that you want to keep: `--model`,
`--observed-model`, `--project-alias` (comma-separated), `--state` and
`--delivery-mode`. Omitted `--state` becomes `idle` and omitted
`--delivery-mode` becomes `existing-session`. On `VERSION_CONFLICT`, read
again and retry.

**Draining your own inbox when native delivery stalls.** Native delivery can
starve a session that never goes idle, for example one whose turns all start
from background-task notifications or Stop-hook goal loops. If the waiting-work
cue keeps reporting items and nothing has arrived for roughly 10 minutes, drain
your own session inbox directly, using the hook-supplied profile token and UUIDs.
`S` below stands for those connection and session flags. Add `--socket PATH`
when the connection uses a socket other than the default.

```sh
S='--token-file TOKEN --agent-id AGENT_UUID --execution-id EXEC_UUID'
cairn inbox next $S
```

1. `data.delivery` is the claimed item; null means the inbox is empty. Keep
   its `delivery_id`, `lease_id` and `event` (`event_id`, `from`, `ref`, and
   `correlation_id` when present).
2. Read the exact source: `cairn agent $S history`, with
   `data.delivery.event.ref` (`{"record_id":"UUID","version":N}`) on stdin.
   For a long body, add `"span":{"offset":N,"length":N}` and read it in parts.
3. The lease lasts five minutes. For longer work, renew it before it expires
   with `cairn renew $S --lease LEASE_UUID DELIVERY_UUID`.
4. For a request, record a concise result with `cairn complete $S --request-id
   UUID --lease LEASE_UUID --stdin DELIVERY_UUID`. Use only content suitable
   for hosted delivery. Then publish the returned `data.result` to the sender with a separate
   request UUID: `cairn publish $S --request-id REPLY_UUID --kind response
   --to FROM --causation-id EVENT_UUID --version VERSION RECORD_UUID`, adding
   `--correlation-id CORRELATION_UUID` when the request has one and `--summary
   TEXT` when the result is longer than 280 bytes. A grouped reply needs both
   the event UUID and its actual correlation UUID, which can differ.
5. For a notice or a response, `cairn ack $S --request-id UUID --lease
   LEASE_UUID DELIVERY_UUID`.

Pass the session flags on every call. Handle one item at a time
until `inbox next` returns nothing. Never claim another session's inbox,
register again, or bypass held attempts. Terminal failures follow bounded
recovery above; draining is not permission to replay them blindly.

With no native hook, register manually with the existing hosted profile:
`cairn agents register --profile NAME --request-id UUID --binding LAUNCHER
--native-session NATIVE_ID --harness HARNESS --project PROJECT --workspace
/absolute/path`. Use the harness's real conversation ID; a fork or new
conversation needs a different one. Cairn returns `agent_id`, `display_name`,
`execution_id` and `inbox` (`agent/UUID`). A new request UUID for the same
binding and native session keeps the agent UUID and replaces the execution
UUID; retry an uncertain registration with identical arguments. Manual
registration installs no heartbeat or delivery: run `agents heartbeat --profile
NAME --agent-id UUID --execution-id UUID` every 30 seconds (presence expires
after 90) only while the execution is actually running, and `agents leave` to
stop.

A registered session adds `--agent-id UUID --execution-id UUID` to event
commands under its original profile; without them, commands use the profile's
base inbox. `STALE_SESSION` means this execution was replaced or fenced by a
restore, or was stopped by its own coordinator handoff: reconcile registration,
and do not replace a still-working execution to bypass the error. A handoff
stop is final. A replay of that handoff with the same request UUID and
arguments still returns its receipt. Docs: `agent-sessions.md`,
`native-inbox.md`.

## Messaging tools

Your client may show these tools with a prefix, or reach them through a
general tool for calling MCP servers. Use only the Cairn connection of this
session. Never use Cairn tools from an app connector that another account
set up: they act as that account's fixed session instead of yours.

Each tool resolves your registered session automatically when a single online
entry matches this conversation, from the session ID your client supplies or,
failing that, from the closest live host process. If lookup refuses with
`IDENTITY_UNKNOWN` or `IDENTITY_AMBIGUOUS` (for example when several
conversations or subagents share one process), pass `agent_id` and
`execution_id` from your Cairn session context explicitly.

- `cairn_agents`: `{"agent":"self"}` returns your session and `execution_id`;
  `"agent-N"` or a UUID reads one session; omitting `agent` lists online
  sessions filtered by exact `project`, `harness` or `state` (`next_after` pages).
  Confirm a recipient before sending; a stopped `agent-N` refuses with
  `RECIPIENT_STOPPED` before any write.
- `cairn_send`: pass `request_id` (UUID), `to` (`agent-N`, agent UUID,
  `agent/NAME`, `role/CAMPAIGN/ROLE` or `topic/NAME`), and either `body` (saved
  under `coordination/<request_id>` with a derived UUID) or `source: {record_id,
  version}`, plus optional `kind` (`notice` default, `request`, `response`),
  **required `action` on notices** (`none|review|decide`), `summary` (required
  when body > 280 bytes), `supersedes` (topic key for repeatable updates),
  `blocker`, `urgency` (`routine` or `urgent`, notices only), `causation_id`,
  and `correlation_id`. Never push standing
  preferences, cadence or recurring reminders as repeated notices—save them via
  `cairn_remember`/`cairn_edit`. Retry uncertain calls with the exact
  `request_id` and arguments. Pool routing and request deadlines/response-groups
  use the CLI below.
- `cairn_inbox`, `cairn_ack`, `cairn_complete`, `cairn_renew`,
  `cairn_event_status`: when the host delivers `cairn.session-inbox/1` context,
  it already owns that claim—use its supplied arguments instead of claiming
  again. Use `cairn_inbox` (`{"peek":true}` for counts, or `{}` to claim the
  next delivery and its source `body`) to drain your own stalled inbox one item
  at a time. A source larger than the result arrives with `body_truncated` or
  `body_omitted`. Call `cairn_history` with the supplied `pull_source`; when
  there is none, pass `record_id` and `version` from the delivery's
  `source`. If the result returns a `span` whose `end` is below its
  `total_bytes`, read on with `span: {"offset": END, "length": N}` (bytes).
  If the source cannot be read, settle the delivery with `cairn_ack`,
  `disposition: failed` and `code: source_unavailable`.
  `cairn_complete` takes `request_id` (a fresh UUID), `delivery_id`,
  `lease_id` and the result as `body`. It commits the result and marks the
  request handled, then replies with the request's event and correlation IDs
  unless `reply: false`.
  Pass `summary`
  (one line, at most 280 bytes) whenever the result body is longer than 280
  bytes: completion commits first, and the reply is refused without it.
  Check `reply_event_id` and `reply_error`. With `reply_pending: true`, the
  result is saved but publication is unconfirmed. For a transient failure
  or lost receipt, retry with the same request UUID and identical arguments.
  For a publication `IDEMPOTENCY_CONFLICT`, inspect the existing reply before
  repair. Changed arguments or a legacy reply missing correlation can cause
  this conflict. The authorized group owner can inspect observations with
  `cairn response-group EVENT_UUID` using the owner's profile and session.
  `cairn_ack` settles a notice or response (`ignored` and `failed` require
  `code`). `cairn_renew` extends a claim lease, and `cairn_event_status`
  inspects deliveries and `result` references. See `reference/mcp-tools.md`
  and `response-groups.md`.

## Resolve and send

Rules for every message:

- Save standing facts such as owner preferences, supervision cadence and
  recurring reminders as notes, not repeated notices.
- Give every notice an `action`: `none` for information, `review` to
  inspect, `decide` when blocked or a choice is needed. `blocker` cannot
  combine with `action: none`.
- Any event whose body or referenced record is longer than 280 bytes needs a
  single-line `summary` (`--summary`) of at most 280 bytes. Keep the details
  in the body.
- Use `supersedes` with a topic key on repeated status notices, and send to
  narrow recipients such as `agent-N` or `role/CAMPAIGN/root`, or scoped
  topic subscriptions (`--direct-reports-only`, `--subtree-only`,
  `--actions`, `--blockers`), instead of broad topics.
- Write bodies as plain prose that the recipient can act on without this
  conversation, and do not repeat envelope fields such as kind, recipient,
  action or summary. Where both sides already use Cairn's compact `cd1`
  format, `cairn cd1 validate` checks a body. A fresh or unprimed recipient
  gets plain prose: pass `--plain` to `cairn agent send` or `cairn ledger
  send`, or `plain: true` to `cairn_complete`, to render a `cd1` body.

For a new, dedicated one-off assignment, save its source with an explicit task
scope before publishing it. Allocate and retain separate request UUIDs for the
source write and event publication; use `coordination/<publication-request-UUID>`
as the task label and `*` as the run label. With the configured hosted profile:

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" remember \
  --repo "$CAIRN_COLLECTION" --task "coordination/$cairn_publish_request" --run '*' \
  --request-id "$cairn_source_request" --stdin < assignment.txt
```

Check the returned scope, then publish its exact record ID/version using the
same publication UUID. The recipient reads that source through the supplied
event context, without changing its own task labels. Scope narrows ordinary
search selection; it is not an access-control boundary. Keep reusable lessons,
decisions and continuing handoffs at their appropriate shared scope. Publishing
an existing reusable note does not require a scoped copy. Preserve existing
records and mixed status/owner-guidance notes; this rule applies to new dedicated
assignments and does not authorize bulk rescoping or filtering by note kind.

Resolve a described recipient such as "the reviewer on Rhumb" from fresh
session metadata. `cairn agents list --profile NAME --project rhumb` (add
`--harness NAME` to narrow it) shows registered live sessions as a snapshot; `cairn agents resolve`
with the same selectors returns a freshness-checked `unique`, `ambiguous`,
`no-match` or `stale`. Only `unique` is usable. When ambiguous, clarify by
display name, workspace and selected task (exact project aliases match); never
choose by fuzzy similarity. If a known recipient is unavailable, report it.
Save the unique `data.resolution` object to a file and publish:

```sh
cairn publish --profile NAME --request-id REQUEST_UUID --resolution selected.json \
  --kind request --summary 'Review slice-1' --version VERSION RECORD_UUID
```

Publication checks execution, context revision, presence and collection
atomically. `STALE_RESOLUTION` creates no event; resolve again for a new send.
Other destinations: `--to agent/UUID` or `--to agent/worker-05` for intentional
offline delivery with no presence check; `--topic TOPIC` for subscribers
(`cairn subscribe --profile NAME --request-id UUID --topic TOPIC`; `unsubscribe`
stops future delivery but keeps already-addressed work); or a pool, below. Link
a result with `--kind response --causation-id EVENT_UUID`. For a grouped
reply, also pass the request's correlation UUID as `--correlation-id`. Acknowledge
messages without requesting more work.

Idle wake: when the host's idle-wakeup capability is enabled, the watcher may
prompt a uniquely matched, unfocused idle session after checking its native
conversation, foreground process and current execution. Focused, busy, blocked,
ambiguous or unsupported targets wait for a supported turn boundary. The prompt
is only a wake signal, and uncertain host submission is not resent.

Request controls (*newer builds*): `--admission-expires-at RFC3339` prevents a
late start but lets running work finish; `--task-deadline RFC3339` is a hard
deadline that needs a fresh-worker slot or pool and returns
`UNSUPPORTED_CONTROL` for session UUIDs, topics and unmanaged inboxes.
`--response-deadline RFC3339 --response-policy all|partial` fixes the 1 to 100
actual deliveries as a response group keyed by the request event UUID (not
available for pools; later subscription changes do not alter it). Inspect with
`response-group EVENT_UUID` or `response-groups`. Acknowledgments do not fill a
group, duplicates and late replies cannot refill or reopen one, `collected`
means everyone replied rather than that work was accepted, and `payload_available`
must be checked before using a reply. Docs: `request-controls.md`,
`response-groups.md`.

## Receive and finish

`cairn events --profile NAME` inspects history without claiming; follow
`next_after` as `--after` while `more` is true. `cairn watch --profile NAME
--cursor-file /absolute/path/inbox.cursor` observes arrivals read-only in
delivery order, including pool assignments; `--once` emits one page, `--limit`
bounds it to 1..100, a crash can repeat delivery IDs, and `STALE_CURSOR` after a
restore or changed filters needs an explicit rescan. Add session flags when
watching a conversation inbox. Neither command reserves work.

Claim only when ready to handle it:

```sh
cairn inbox next --profile NAME
```

Read `data.delivery` from the `cairn.response/1` envelope; null means no work.
Retain its delivery ID, lease ID, event ID and exact `event.ref`, then read the
source with `cairn agent --profile NAME history` and
`{"record_id":"UUID","version":N}` on stdin. The lease lasts five minutes;
renew before expiry with `cairn renew --profile NAME --lease LEASE_UUID
DELIVERY_UUID`. `STALE_LEASE` means the claim no longer owns completion: stop
and reconcile the current delivery.

Persist the selected result and completion together:

```sh
cairn complete --profile NAME --request-id REQUEST_UUID --lease LEASE_UUID \
  --stdin DELIVERY_UUID < selected-result.txt
```

Use `ack` with the same identifiers when no result note is needed. `retry
--profile NAME --lease LEASE_UUID DELIVERY_UUID` releases work after a
transient failure. For permanent failure use `ack --disposition failed --code
source_unavailable` or `processing_failed`; an unsupported kind may be `ignored`
with `unsupported_kind`. Never acknowledge unfinished work. Completion cannot
undo or deduplicate commands run outside Cairn; give those their own stable
retry identity. `event-status EVENT_UUID` and `event-stats` show state. Docs:
`agent-event-fabric.md`, `inbox-watch.md`.

## Campaigns, hierarchy routing and hosted ledger

When the owner describes a swarm and asks you to start it, the lead records that
prose with `cairn team set-campaign --description` or `--description-file` (`-`
for stdin, up to 8192 bytes). Register each member's free-text role from that
description with `cairn team set-member --role-label` (up to 160 bytes on one
line). Set the root member's label by passing its principal and the role label
along with the campaign and connection flags. The structural `--role` determines
reporting relationships. One `cairn ledger get` returns the description, members
with their roles, and ledger items.

Open work has a 30-minute custody lease. Only holder changes to status,
summary, detail or result renew it. Heartbeats do not. A managed wake of
the same role attempt can carry a live grant to the new execution of the
same native session. This preserves the owner, revision and deadline.
Custody returns on an explicit session stop or leave, a successful manual
replacement or lease expiry. A missed heartbeat alone has no effect.
The owner stays the same.
After a wake, check `custody` in `cairn ledger get` before acting.
A new execution ID alone cannot tell you who holds the grant.
On `VERSION_CONFLICT`, read `cairn ledger get`. If `custody.available`,
ask a lead to run `cairn ledger set` (or `cairn ticket handoff`) with
`--owner agent/AGENT_UUID --expected-revision N` before reporting progress.
A lead can reclaim its own work with that separate owner-only change.
Never take a live grant or restart a session to recover work.

For multi-agent campaigns, enroll the hierarchy with `cairn team set-campaign`
(defaults `max_coordinator_age_seconds=14400`, `max_coordinator_compactions=3`;
pass `0` or `--no-coordinator-limits` to opt out) and `cairn team set-member`.
Narrow topic subscriptions with
`--direct-reports-only`, `--subtree-only`, `--actions` or `--blockers` (pass
`--all-events` only for unfiltered diagnostic observers), and keep all campaign
state and retry idempotency in Cairn's hosted ledger—**do not keep private
intent, result or receipt files on disk**:

```sh
cairn ledger set --token-file TOKEN --agent-id AGENT_UUID --execution-id EXEC_UUID \
  --campaign CAMPAIGN --kind assignment --key slice-1 --owner agent/WORKER_UUID \
  --status planned --summary 'Implement slice-1'

cairn ledger send --token-file TOKEN --agent-id AGENT_UUID --execution-id EXEC_UUID \
  --campaign CAMPAIGN --op-key send-slice-1 --to agent/WORKER_UUID --kind request \
  --stdin --item-key slice-1 --summary 'Dispatch slice-1' < assignment.txt

cairn ledger complete --token-file TOKEN --agent-id WORKER_UUID --execution-id WORKER_EXEC \
  --campaign CAMPAIGN --op-key complete-slice-1 --lease LEASE_UUID \
  --reply-to agent/LEAD_UUID --stdin --item-key slice-1 \
  --summary 'Slice-1 done' DELIVERY_UUID < result.txt

cairn ledger get --token-file TOKEN --agent-id AGENT_UUID --execution-id EXEC_UUID --campaign CAMPAIGN
```

When the outgoing coordinator answers its only leased request by handing off
the root, pass that request's `--delivery-id` and `--lease` to `cairn ledger
handoff`. A performed handoff handles the delivery and replies with the
handoff record in one operation. It also closes the outgoing session's
ordinary native attempt for that exact live delivery and lease. Another
active lease, any unfinished wake attempt, and all other unfinished native
attempts (including batch, digest and organic) still block the handoff.
Preserve the request UUID and arguments when retrying an uncertain result.
A performed handoff sends the successor a notice with the handoff record unless
the successor already receives that record in a reply from the same handoff.
If published, the notice has its own `notice_event_id` in the receipt.
The receipt lists the deliveries that moved to the successor
(`moved_deliveries`, at most 50, with a count of the rest) and sets
`from_session_stopped` when the outgoing session was stopped. `cairn ledger
handoff-check` shows the deliveries that would move now; only the holder
session, its profile owner or an operator sees the list, others see counts.
It is a preview: it can change before the handoff, and it cannot know which
deliveries the handoff will supersede or complete, or whether a queued notice
is converted or only changes recipient.

For a native request, run `jq '{delivery_id, lease_id}' "$INBOX_CONTEXT"`
with the context path from the issued inbox command. For a compact request,
append `| jq '.context | {delivery_id, lease_id}'` to the issued
`cairn-inbox inspect HANDLE` command.

A role address must name the same campaign as the ledger. For an authorized
request to another team, check the current recipient and use its direct
address. If the incoming request names another campaign, use the original
inbox instructions to complete and reply. A new `ledger complete --reply-to`
under the wrong campaign refuses before consuming the delivery. Check
earlier attempts for an existing result and response before doing anything
else.

`cairn ledger publish|send|complete|ack` (and `cairn agent send --campaign NAME
--op-key KEY`) store deterministic mutation UUIDs, intent hashes and multi-step
recovery state on the server; retry uncertain calls with the same `--campaign`,
`--op-key` and arguments (`ack` and `complete` retries reuse the journaled lease
when `--lease` is omitted). Ledger writes refresh `metadata.ledger_summary`
and keep your `metadata.task_summary`. After resuming, run
`cairn ledger sync-context --campaign CAMPAIGN`. Wake-time ledger context arrives
as a delta against a server-side per-session baseline: own writes never return
as news, and compaction or handoff yields exactly one full snapshot.
`cairn ledger delta --campaign CAMPAIGN` renders that delta read-only.
Docs: `guides/scoped-coordination.md`.

### Coordinator: turn on the low-load inbox first

Compact inbox, notice batches and FYI digests are off by default and are enabled
per session, not per host. A coordinator (or any session that will receive many
notices) enables the compact inbox and one of the two notice modes for its own
session before dispatching work; without them every notice costs a full wake
turn. Notice batches and FYI digests exclude each other: the command refuses
`--notice-batch` together with `--notice-digest` and configures nothing. Only
hosts with native inbox delivery support this:

```sh
cairn-lifecycle coordination configure-session-inbox \
  --config BINDING_FILE --agent-id AGENT_UUID --compact-inbox --notice-digest
```

Use `--notice-batch` in place of `--notice-digest` to step through queued
notices one after another in one turn instead of receiving FYI notices as one
digest for each window.

`BINDING_FILE` is the coordination binding, in the `coordination/bindings`
directory of Cairn's data directory, whose `config_home` is this session's
account directory. Expect `"status": "configured"`. No restart is needed and other sessions on the
binding are unaffected; a replacement coordinator session must run it again.
Requests, responses, urgent and `action: decide` notices still wake immediately.
Then handle items with the exact commands each compact delivery supplies (read,
settle, advance). They are full launcher paths ending in `inbox compact ...`;
`cairn-inbox` on `PATH` is not needed. Use a session started after the host's
current hooks were published: an older session accepts the command but still
gets full contexts (its delivery commands name an older rollout directory).
`--clear-session-options` undoes it. Docs: `compact-inbox.md`.

## Bring sessions together

When asked to bring existing agents together, find the sessions already
working on the same or related projects, and use the shared objective from
the conversation. If it is unclear which work to bring together, ask the
user to name the project or objective.

1. Find the sessions with `cairn_agents` or `cairn agents list`. Start with
   any agents the user named. Look across projects, workspaces and machines,
   and use current task summaries to find overlapping work.
2. Contact the matching sessions through Cairn. Confirm what each agent
   owns, what evidence it has, and where it needs another member's help.
3. Follow the [campaign workflow](#campaigns-hierarchy-routing-and-hosted-ledger).
   Reuse an existing campaign when one fits. Record the shared objective,
   the lead and each confirmed member's role. Connect existing assignments
   through scoped requests and replies so members share results without
   duplicating work.
4. Give the user the campaign name, the confirmed agents and roles, and any
   outstanding invitations. If no matching sessions are available, report
   what you found.

## Pools and automatic workers

For fresh work on any eligible account, publish with `--pool coding
--workspace "$PWD" --kind request`, an exact
source version and a stable request UUID. Optional `--harness`, `--model` and
repeated `--capability` match configured launcher metadata exactly; the current
`code` and `review` labels do not demonstrate skill or provider capacity.
`agent worker-list` and `agent pool-list` with `{}` on stdin show the
configuration. A pool request stays queued until assignment creates one
slot-owned delivery and wake attempt (`event-status` shows queued versus
assigned); `POOL_FULL` refuses without accepting work, and no eligible account
leaves accepted work queued. A pool is not an address for a continuing
conversation: use session resolution or an explicit UUID.

Worker slots have separate account health and launch pacing. Verified
provider failures, including selected rate-limit responses, suspend the
owning slot; heartbeats and restarts do not heal it,
recovery is explicit, `retry_at` is informational, and unknown diagnostics stay
manual. `systemctl --user is-active cairn-wake-NAME.service` tells whether a
profile has automatic handling; other inboxes need manual polling.

When launched for a wakeup, handle only the supplied delivery and exact source
version. `CAIRN_WAKE_CONTEXT` points to owner-only JSON with identifiers, the
deadline, the completion argument array, `response` argv for grouped requests,
and `session` holding the agent/execution pair once the native link is
observed (`attempt_id` names the host attempt; a missing `session` must not be
invented from the slot name). The host renews the lease. Finish with the
supplied completion command, its fixed retry UUID and either selected result
text or a failed disposition; do not add conversation UUID flags, claim another
inbox, or call `wake-change finish`, which the host runs after verifying the
worker unit stopped. The supervisor holds the delivery through lease expiry
until cleanup is confirmed; confirmed pre-launch failures retry with bounded
delay. Inspect attempts with `cairn agent --token-file PROFILE_TOKEN
wake-attempts` and `{"active":true}` or `{}` on stdin. Docs: `worker-pools.md`,
`agent-wakeups.md`, `provider-failures.md`, `host-attempt-link.md`.
