# Changelog

Tagged releases have version headings. Dated entries summarize earlier
development changes by source-commit date. Git history holds the complete
chronology.

Installed binaries change independently from this source history. Check an
installation with `cairn version`; use
`cairn agent --token-file TOKEN_FILE version` to compare the client and running API.
See [build identity](docs/build-identity.md) for unstamped builds and MCP
processes.

## Unreleased

- Search no longer stops when a scope passes 10,000 active notes
  (CAIRN-1114). Every search, pull and launch check in a larger scope used to
  fail with `BUDGET_REFUSED`. A scope of up to 15,000 notes is now evaluated
  whole, with about 60% less server CPU per note. A larger scope evaluates its
  privileged notes and the newest, most specific ordinary notes up to that
  limit, plus any visible exact references and the other sides of their open
  conflicts, and counts the rest in `omitted.SCAN_LIMIT`. Pulls and launch
  checks also evaluate the notes their receipt returned. Page offsets and
  failure-signature matching no longer stop at 10,000. See
  [scope size](docs/index-and-pull.md#scope-size), which also lists the
  receipts that older binaries cannot read after a rollback.

## v0.1.2

- On x86-64, the [curl installer](docs/install.md#if-search-by-meaning-is-off)
  installs Cairn with keyword search when a search-by-meaning prerequisite is
  missing or the worker's self-test fails. Before, it installed nothing. It
  prints the reason and a retry command. During an upgrade, the worker that was
  already active stays selected. Download, checksum and search-by-meaning
  integrity failures still stop the installer before it replaces any binaries,
  and so does an active worker that does not match its selection record.
- `semantic_package.py stage` now exits 3 on an integrity failure and 4 when
  activation would change the embed identity of an existing index. Other
  refusals still exit 1. See [staging](docs/semantic-package.md#staging).

## v0.1.1

The x86-64 installer now completes on slower CPUs. Its check of search by
meaning gave each test document 90 seconds, so v0.1.0 stopped with "worker
exchange deadline exceeded" on machines such as a Google Cloud e2-standard-4
and installed nothing. Each document now gets 10 minutes. The API's background
indexer uses the same limit, so the slowest notes can be indexed too. Existing
stores are not re-embedded.

## v0.1.0

The first tagged release adds [installation and upgrades with curl](docs/install.md).
The installer selects a Linux x86-64 or ARM64 archive and verifies its SHA-256
checksum before installing. You can start a private PostgreSQL store and connect
a client without a Go toolchain. On x86-64, the installer also qualifies and
activates the existing local worker for search by meaning. The ARM64 release
provides keyword search.

On Ubuntu 24.04 and later, x86-64 installation requires bubblewrap to create
unprivileged user namespaces. The
[Ubuntu namespace setup](docs/install.md#allow-bubblewrap-user-namespaces-on-ubuntu)
gives the probe and the steps to load Ubuntu's profile for `/usr/bin/bwrap`
while keeping the system-wide restriction enabled.

## 2026-12-14

- `cairn profile create` and `cairn connect preview` accept `--collection`
  for the name that groups a project's notes. `--repo` still works there as
  an alias, and two different values are refused.

## 2026-12-12

- [Memories in Swarm view](docs/swarm-view.md#memories) lets you browse
  saved notes, search their text, filter by kind and read the current
  version on a desktop or phone. Local-only notes stay on loopback.

## 2026-12-11

- [Your first day with Cairn](docs/day-one.md) includes a disposable local
  campaign and portable skills for memory and coordination. The Hermes
  installer includes the coordinator when messaging is enabled and keeps
  existing custom skills.
- The event admission policy schema uses the published repository URL
  as its `$id`. Update external schema references if you pinned the old URI.
- The model overhead audit accepts repeatable `--codex-home` and
  `--claude-home` options for additional profiles.

- Campaign start turns one request into a staffed campaign (migrations
  115 to 117). A chief of staff, which can be any registered session or a
  script, previews and starts a team of lead, builder, independent reviewer
  and documentarian, with optional dispatch. A requested dispatch counts
  toward readiness. After acceptance, a pending dispatch keeps the start
  `enrolling`. If it fails and no roles are pending, the start is `partial`.
  Workers report to the lead until dispatch enrolls. Staffing preferences are
  versioned per collection and project and can be overridden for one
  request; hard constraints filter candidates and soft preferences rank them
  deterministically, with no vendor defaults. Every role gets distinct
  capacity, and blocked roles report a code such as
  `distinct_capacity_unavailable`. The selected lead accepts from its own
  session and becomes the campaign root, which enrolls the team; the chief
  receives progress notices and the reviewed result, all correlated by start
  ID. Repeating a start with the same request UUID returns the same start,
  and `retry` replaces only the roles you name. After the lead accepts, the
  chief can retry only with the accepted preferences; changing staffing needs
  the campaign root or an operator. A shareable start uses launcher slots and
  hosted sessions; a `--local` start uses only sessions registered for local
  delivery, and `preview --local` shows and snapshots that team. A preview
  marks an existing session's model as `session_reported` and its route as
  `unverified`. A newer notice about a
  start replaces the chief's older pending notice on the same topic. A role
  whose session fails after it was staffed becomes `failed` and can be
  retried. An accepted lead's failure needs a coordinator handoff
  (`cairn ledger handoff`) followed by `cairn campaign reconcile`. Stored
  preferences change only through the operator CLI. The `cairn campaign`
  commands and the single `cairn_campaign` MCP tool cover the same actions.
  See
  [campaign start](docs/guides/campaign-start.md).
- `cairn-campaign-launch` keeps continuing harness sessions running for
  campaign roles without a terminal multiplexer or chat gateway. One launcher
  configuration with several slots can staff a whole starter team. Each role
  binds only after its own native coordination hook reports the session's
  agent and execution UUIDs. The launcher's `token_file` is a dedicated
  profile created with `cairn profile create --campaign-launcher`, and only
  the launcher service reads it. Its `session_token_file` is the ordinary
  profile that the role harness's coordination hooks use. A launched role
  registers under that ordinary profile, and its launch context carries no
  launcher credential. `session_token_file` is required, must be an
  owner-only file distinct from `token_file`, and must own the session the
  launcher binds. The configuration must be one JSON document in a regular
  file that you own and only you can write. The launcher binds a role as
  soon as its hook reports the session. Subscription-only launchers strip paid API keys, refuse provider
  arguments, environment and settings, and check the harness sign-in, and a
  quota or authentication failure marks
  the launcher unavailable without falling back to another provider. After a
  restart the launcher resumes saved sessions or fails lost launches so they
  can be retried. When a start completes or is cancelled, the launcher stops
  its headless roles. Each role runs in its own
  `cairn-campaign-role-PREFIX-ATTEMPT_ID.service` unit, with a prefix derived
  from the collection and launcher name; `cairn-campaign-launch status`
  prints it. `scripts/install-campaign-launcher.py` installs one launcher as
  a user service that is ready once registered, needs `--force` to change an
  installed configuration, and with `--uninstall --name NAME` withdraws and
  removes an idle launcher. See
  [configure a headless launcher](docs/guides/campaign-start.md#2-configure-a-headless-launcher).
- A Hermes chief can run without a terminal multiplexer. Install its
  coordination plugin with `scripts/install-agent-coordination.py --harness
  hermes --native-delivery --idle-wakeup --no-herdr`; the installer keeps the
  normal presence watcher. When the profile grants
  `plugins.entries.cairn-coordination.allow_gateway_injection: true`, Cairn
  wakes an idle Telegram or Signal chat through Hermes's durable gateway
  automation queue. Campaign progress and the reviewed result then appear in
  the chat and thread that asked for the work, and a retried wake replays the
  queued message instead of posting it twice. Cairn wakes only a chat where
  a person has already written, honors the connector's allowed users, and
  needs no patched Hermes; the plugin runs with the default
  `plugins.isolation: in_process`.
  `scripts/install-hermes-integration.py --messaging` exposes the messaging
  tools, including `cairn_campaign`, and a reinstall keeps the flag. See
  [start from chat with Hermes](docs/guides/campaign-start.md#start-from-chat-with-hermes).
- Delivery alerts now publish to Prometheus instead of Plane.
  `prometheus_file` atomically replaces a node_exporter textfile with current
  `pending_starved` and `hold_stalled` sessions, delivery counts by kind,
  oldest age, thresholds, diagnostic labels, and scan completeness and
  timestamp series. Prometheus or MetricsQL rules own firing and
  Alertmanager owns grouping, repeats, and resolution; Cairn no longer creates
  or closes Plane work items for these conditions. The optional state file
  retains the last renderable snapshot so an incomplete scan does not clear a
  condition it did not cover. Without `prometheus_file`, it only reports and
  writes no state or metrics (a `state_file` path still gets its directory and
  `.lock` file). See
  [prometheus alerts](docs/delivery-health.md#prometheus-alerts).
- An inbox-recall wake can now carry the documentarian brief and the campaign
  ledger delta together when both fit. If only the brief fits, the delta stays
  queued. The hook acknowledges the delta after saving session state and
  successfully writing the full output that carries it. A failed write leaves
  the changes available for the next wake. See
  [scoped coordination](docs/guides/scoped-coordination.md).
- The campaign cost report requires distinct acceptance evidence for each
  assignment. If two assignments share the same final acceptance receipt,
  both show `unknown`. Manifest receipt bindings are checked against every
  observation of the attempt. The resource export also includes campaign
  requests sent directly through the event API that have no current ledger
  item, so their costs can be attributed. See
  [accounting rules](docs/run-resource-report.md#accounting-rules).
- When a compact or resume has too little room for any saved source reference,
  the lifecycle hook reports `budget_deferred`. Operators can distinguish
  references that did not fit from an empty source inventory. See
  [session source inventory](docs/source-inventory.md#session-source-inventory).
- Documentation was reconciled with the shipped Go lifecycle engine, schema
  114, current MCP/API/CLI surfaces, and Prometheus delivery alerts. The
  shipped operator-attention plan and the retired F02 inbox-caller contract
  were removed; the operator-attention choices now live in
  [decision 0029](docs/decisions/0029-operator-attention-and-decision-desk.md),
  with current behavior in the [Swarm View](docs/swarm-view.md) and
  [issue evidence](docs/issue-evidence.md) guides.
- The operator guides now explain which Agy hook settings survive an interrupted
  publication, how to verify an API under a custom `CAIRN_HOME`, and which
  fields to expect in a staged lifecycle binding. See
  [lifecycle staging](docs/operator/lifecycle-staging.md),
  [deployment](docs/operator/deployment.md#verify-client-access), and
  [installed generations](docs/lifecycle-bundles.md#identity-and-binding).

## 2026-12-10

- Campaign wakes now carry the session's campaign ledger state (migration
  110): one budgeted full snapshot, then only the items changed since a
  server-side per-session baseline of what the session was actually shown.
  Own writes are absorbed at write time, an unseen external edit followed by
  an own partial write stays owed, and compaction, handoff, execution, or
  generation changes reset to exactly one budgeted full snapshot; over-budget
  items stay owed and are reported. An item that moves out of a session's
  view, such as an assignment reassigned away, is reported once to the
  session that held it. Baselines survive
  API and session-host restarts. `cairn ledger delta` renders the same delta
  read-only, and `CAIRN_DISABLE_CAMPAIGN_DELTA=1` turns wake deltas off.
- Campaigns can enroll an optional singleton dispatch role (migration 114)
  with `team set-member --role dispatch` and a Lead-set
  `--mandate RECORD@VERSION`. Dispatch brokers worker traffic for the Lead:
  it has ledger authority over its subtree and escalates decisions and
  blockers, but it cannot accept final results, set holds or constraints,
  change campaign configuration, or manage special roles. Completions in its
  subtree land in `review` for the Lead. Replacement and retirement move its
  reports, ledger items, and pending deliveries atomically.
  `cairn agent dispatch-status` (MCP `cairn_dispatch_status`) shows the
  binding, backlog, and escalations, and the coordinator load report pairs
  Lead and dispatch load. See
  [Run a campaign dispatch](docs/guides/campaign-dispatch.md).
- Campaign roots can record corrections as constraints, a fifth ledger kind
  (migration 113). Only the
  campaign root or the operator writes them, with
  `cairn ledger set --kind constraint`, `--replaces` prose, an optional
  `--expires`, exact supersession (`--supersedes-key` and
  `--supersedes-revision`), and `--expected-revision` on updates;
  `cairn ledger history` reads every revision. Campaign deliveries carry
  active, eligible constraints in `campaign_context` under a 2,048-byte cap.
  Shareable events exclude local constraints. Setting
  `CAIRN_CAMPAIGN_CONSTRAINTS=off` on the API service replaces eligible
  constraint text with a disabled marker.
- `cairn agent pull-batch` fetches up to 32 known sources in one call under
  one aggregate byte budget and names every item's outcome, and
  `cairn agent index-refs` mints fresh pulls for exact record versions
  without a new search. Migration 112 adds a per-session source inventory of
  references only (`cairn agent sources list|retain|drop`); compact or resume
  SessionStart restores a bounded references-only block that asks the model
  to re-fetch, and `source_inventory_restore: false` turns it off. The
  lifecycle hook records only what its output carries (API `source-emitted`,
  verified against the stored bytes), never the bodies it pulls and drops. See
  [batch pull and source inventory](docs/source-inventory.md).
- Searches, pulls, and evidence pulls can debit one shared recall allowance
  per context window (migration 111), so a session cannot spend its whole
  context through many individually legal calls. Context that the
  lifecycle hooks restore or deliver on a wake is not charged yet. It is
  opt-in: `window_budget_bytes` per call,
  `cairn mcp --recall-window-bytes N` as the MCP default (calls may only
  match or lower it), or `cairn agent search --window-budget-bytes N`.
  Optional entries are trimmed with `WINDOW_BUDGET` once the window is spent,
  each response reports what remains, and new executions and compactions
  start a fresh window. See [recall window](docs/recall-window.md).
- `cairn resource-export` (a local, payload-free operator command) and
  `scripts/run_resource_report.py` report an offline per-campaign cost per
  accepted assignment for worker, coordinator, recall-selector, and
  capture-selector usage from retained local evidence, with retries as a
  dimension, coverage per source, and owner-burden counts kept beside token
  costs. Missing usage is a stated gap, never a silent zero: an exact figure
  needs manifest `role_coverage` declaring each usage role complete, and
  earlier dispatches of a re-dispatched item are exported and must be
  linked or declared campaign overhead. Acceptance comes from the final
  attempt's receipt. Native session attempts carry no receipt, so a manifest
  `assignment_receipts` entry binds one to the attempt with
  `attempt_namespace` and `attempt_id`. See
  [run resource report](docs/run-resource-report.md).
- Campaign assignment results can be marked `deliverable` or `evidence`
  (migration 109); unmarked results are `evidence`. Mark one at
  `ledger complete --item-result-role deliverable`, correct it with
  `ledger set --result-role`, filter with `ledger get --result-role`, or
  confirm it at `ticket close --result-role`. The Swarm Line has a new
  Deliverables section that lists exactly the completed assignments marked
  `deliverable`. The role does not change acceptance or closure.
- The waiting-work cue now uses a display-only hook channel on harnesses
  with a proven owner-only rendering path (Claude `systemMessage`, OpenCode
  TUI toast), so the cue renders for the owner without entering model
  history, recall, or compaction input. Codex, Agy, and Hermes keep the
  prior model-context cue until their display isolation is proven (Codex
  accepts `systemMessage` in its hook schema, but no loopback run has
  proven it stays out of model history). Set `"display_only_cues": false`
  in a binding or `CAIRN_DISPLAY_ONLY_CUES=0` to restore the model-context
  cue everywhere. No delivery depends on the display channel.
- The Muse plugin (0.2.0) now gives messaging a session identity. Its
  launcher registers `MUSE_SESSION_ID`, passes it as `--native-session`,
  and runs a detached heartbeat so it can report the session's departure
  even when Muse tears down the MCP server. With this identity,
  `cairn_agents`, `cairn_send`, `cairn_inbox`, `cairn_ack`, and
  `cairn_complete` resolve the conversation without lifecycle hooks.
  `CAIRN_REGISTER=0` turns registration off. A failed registration still
  starts the memory tools and leaves only the self-scoped messaging tools
  unavailable. Re-approve the MCP server after updating the plugin,
  because its definition changed.

## 2026-12-09

- Muse is now a named client harness. `cairn mcp --client-harness muse`
  reports `muse` in client observations instead of `other` or `unknown`,
  recall, capture, and delivery observations accept the
  label, and telemetry reports can filter on it. Migration 108 widens the
  observation harness checks, so the API database must be at schema version
  108 or later before clients use the new label.
- Muse sessions can install the native Cairn plugin from
  [integrations/muse](integrations/muse/README.md). The plugin bundles the
  shared-memory skill and the Cairn MCP tools, with per-session labels and
  the `muse` harness label. See [Use Cairn in Muse](docs/mcp/muse.md) to
  install it, verify the connection, and turn it off.

## 2026-12-04

- Swarm View gained a Decision Desk. Plant previews up to three active human
  decisions on desktop and two on a phone. **Needs you** shows the full queue,
  supports reminders and review checkpoints on the current browser, and groups
  inbox maintenance separately. Operators can preview cancellation of a stalled
  request, return to an unconfirmed reply, and see a recorded reply while the
  queue catches up. Keyboard users can skip to the main content and keep focus
  inside the phone detail dialog. See [Swarm View](docs/swarm-view.md#needs-you).
- An operator can bind a direct request to an objective, an immutable artifact
  revision and a designated verifier (migration 107). The Decision Desk tracks
  the instruction, the executor's report and the independent checks for each
  required condition. A failed check reopens the issue. See
  [issue evidence](docs/issue-evidence.md).
- ChatGPT connectors can opt in to signed `cairn.inbox.requested` notifications
  for new pending direct requests that match the subscription's exact summary.
  The notification carries the event ID and kind. The connector reads the
  request through its existing inbox tools. See
  [ChatGPT inbox events](docs/reference/mcp-tools.md#chatgpt-inbox-events).
- New native inbox contexts bind completion and reply to the configured
  collection. Replies carry a short summary, and the full result stays in the
  referenced record version, including results over 280 UTF-8 bytes. See
  [native inbox delivery](docs/native-inbox.md).
- CLI help now works offline for operator commands and individual agent
  operations. Use `cairn help swarm-view` and `cairn help backup-restore`
  to find the commands in each group. See [CLI reference](docs/reference/cli.md).

## 2026-12-03

- Campaign coordinators can enroll a subscription-backed documentarian with
  `team set-member --role documentarian`. The editor maintains a sourced,
  versioned brief and reusable topic notes. Plant and Line show the brief
  beside current ledger state. Worker wakes and coordinator handoffs carry
  that context through compaction and editor replacement. Direct requests
  reach the holder at `role/<campaign>/documentarian`.
- The release spans migrations 099–106 and the CLI, API, Swarm View, native
  tools and lifecycle bindings. Use the [campaign documentarian guide](docs/guides/campaign-documentarian.md)
  to enroll, inspect backlog and failures, replace the holder, and turn it off.
- In a campaign with a documentarian, an ordinary memory write by a worker or
  lead that would enter repository recall is saved as a proposal for that
  editor. The reply of `create`, `edit`, `revise`, `append`, `replace`,
  `set-sections` and `cite` then carries a `documentarian` object with the
  proposal reference and its current disposition; an edited record is
  unchanged. A worker's `supersede` and `delete` of shared guidance are
  refused. A managed campaign document refuses every ordinary edit. A
  campaign without a documentarian, a caller that names no session, the
  campaign root and the documentarian write as before.
- Managed clients name the session they write for: the MCP memory tools, the
  lifecycle capture hook, `cairn agent --writer-session`, and the new
  `Cairn-Writer` request header. The store fences a writer that is not
  current with `STALE_SESSION`. Lifecycle capture alone may finish for the
  execution that has just left.
- Workstream checkpoints are typed. The new `workstream-checkpoint` operation
  saves `Handoff:` notes and registers them (migration 105 adopts the notes
  that exist). It is not curated, and it never makes a second record for one
  workstream: without a named previous version it resolves the workstream by
  its exact title. A title alone makes no record a checkpoint. An ordinary
  edit changes the body of a registered checkpoint, never its title. The `version`
  operation declares the operation in `write_capabilities`. See
  [memory writes in a campaign with a documentarian](docs/memory-write-routing.md).

## 2026-12-02

- Shift activity counts **completed** and **decided** from a new transition
  journal of the campaign ledger: the store writes one record for each change
  of a ledger item's status (migration 097). Each total and the end of the
  list say "not available before" the journal's first record.
- **Landed** counts what `git-land` pushed to trunk. After each push that
  succeeded it records one landing notice with the project, commit, first
  line and session (migration 098, operation `landing-notice`, profile
  `git-land` only). A notice wakes nobody and is never recalled. Until the
  profile is provisioned git-land sends nothing and Shift says "landed: not
  available".
- Plant's shift figure adds completed, decided and landed once each has a
  source and names each type that is not available.
- Capacity in the swarm view shows quota and tokens. `cairn swarm serve`
  reads two usage services of the host on loopback when `--usage-url` and
  `--tokens-url` name them, each with its own reader and status, and stores
  nothing. One line gives the subscription window with the least left;
  **Quota of each subscription** gives each window in words with its reset
  and age; **Tokens** gives the count of the UTC day so far. Plant shows the
  usage measure in its Capacity figure.
- `--subscriptions` names a file that maps each binding to a subscription.
  Capacity lists the online agents of each subscription, and Station names
  the subscription of its agent. An agent with no entry is counted under
  "Subscription not known". See
  [quota and tokens](docs/swarm-view.md#quota-and-tokens).

## 2026-12-01

- The swarm view has an agent directory at `/agents`: every online agent
  with its line, model, harness, host and Herdr pane, a search, and links to
  the agent's Station, inbox and message control. Every agent ID shown on any
  screen is now a link to that agent's Station.
- The Station of a stopped or offline session shows its record: the last
  reported identity and a read-only inbox with held, queued and recently
  ended deliveries. **Inspect inbox** on a "Stopped" row of Needs you opens
  it, and a delivery that an online agent waits on is marked.
- Capacity names the agents of each context group, with the age of each
  measurement and the reason for an agent that is not known.
- On a phone the five destinations of the bottom navigation stay on one line.
- Station writes to, replaces a notice for and cancels for every online
  agent, also one in no campaign. The store scopes each action to that one
  session and refuses it if the session stopped, restarted or joined a
  campaign since the page read it.
- **Reply** answers a request in your inbox, from its row in Needs you or
  from **Requests to you** on the sender's Station. The reply names the
  request as its cause, so a waiting sender resumes. Your delivery stays in
  the inbox and reads "replied, not yet acknowledged" until you acknowledge
  it in order.
- A ledger decision that you own reads "waiting on decision from owner" on
  Plant, Needs you, Line and the Station of the agent that waits on it.

## 2026-11-29

- The swarm view shows how an Antigravity conversation began when another
  agent started it: the first line of the agent message that started it, and
  the sender when that conversation is a live session. The line is read from
  the conversation store under the rules of the prompt line below.
- The swarm view shows what a session was asked. A session that reports no
  task text shows, under "Working on", the first line of the newest prompt
  that was typed into it, with its time. The server reads the line from the
  client's own prompt history file (Claude Code, Codex, Antigravity) while a
  page is open. Text that looks like a credential is replaced by `[hidden]`.
  The server stores and logs nothing, adds no hook, and
  `--prompt-lines=false` turns it off. See
  [what a session was asked](docs/swarm-view.md#what-a-session-was-asked).
- The swarm view reads the context fill of Antigravity sessions from the
  client's own conversation store: the tokens of the last request, the
  client's compaction limit, the model name and the number of compactions.
  It reads the store file read-only with its own bounded reader, takes no
  lock and creates no file beside it, and takes numbers and the model name
  only. A store that it cannot decode shows unknown with the reason
  ([swarm view](docs/swarm-view.md#antigravity-sessions), CAIRN-863).
- A defect in the reader of one session shows unknown for that session and
  does not stop the swarm view. A link inside a transcript directory is no
  longer followed by the readers of Claude, Codex and Antigravity sessions
  ([swarm view](docs/swarm-view.md#context-room), CAIRN-863).
- The landing page of the swarm view shows every online session that is in
  no campaign with what a campaign page shows for a member: the state that
  Herdr reports, what the session works on, its inbox and waits, its context
  room and its pane. No campaign record is needed. `GET /api/swarm/landing`
  gains `agents`, `flow`, `context_room` and `last_sent`, and
  `GET /api/swarm/panes` returns a current observation to a page with no
  stream ([swarm view](docs/swarm-view.md#plant), CAIRN-902).

## 2026-11-28

- The landing page of the swarm view leads with what is live: figures, the
  sessions that work, and the rows that need the owner by type, with rows
  older than 7 days folded. A campaign page has a bounded length
  ([swarm view](docs/swarm-view.md#plant), CAIRN-890).
- `cairn swarm serve` can give the page an address on the owner's tailnet
  (`--tailnet-socket`, `--tailnet-origin`, `--tailnet-login`,
  `--tailnet-clients`), by the owner's decision. Tailscale Serve proxies to a
  Unix socket that only this user and root can reach. The page signs in the
  one named tailnet login from the listed devices without the token. The
  loopback listener and its token do not change
  ([swarm view](docs/swarm-view.md#tailnet-address), CAIRN-826).

## 2026-11-27

- `cairn swarm serve` runs the live campaign page on loopback, and
  `cairn swarm url` prints its sign-in address
  ([swarm view](docs/swarm-view.md), CAIRN-826). The page shows campaign
  members and what each works on, messages with their delivery state and
  registered waits, what needs the owner, and each agent's context state. One
  event stream keeps it current; a reconnect resumes from a cursor and delivers
  each event exactly once. By the owner's decision, Cairn reads actual
  context-window fill from local harness transcripts and says when that
  measurement is unavailable.
- From the page the local operator can send a request or notice to a current
  campaign member, acknowledge a delivery in their own inbox, and cancel one
  recipient's delivery or a wait (CAIRN-833). A cancellation shows the exact
  recipient, the sibling deliveries and the waits it affects first, and the
  confirmation is bound to that preview. The actions are the existing verbs
  under the operator principal; the page adds no session control.
- Messages that Cairn itself published (a wait notice, an overdue checkpoint, a
  fired schedule, a stopped-delivery notice) carry a `system` value in the swarm
  view's events, deliveries and owner rows, so they are not shown as the
  operator's own.
- Swarm leads can record the owner's prose as the campaign description and give
  each member a free-text role label (CAIRN-828). Migration 096 adds both fields.
  Team reads return them, and one `ledger get` also returns the ledger items.
- Removed `cairn work serve`, its HTTP routes, and the embedded `web/workview/`
  page (CAIRN-837). Use the swarm view to inspect live coordination and the
  `cairn work` CLI for work projection, artifacts and advice.

## 2026-11-26

- Fixed nine defects the documentation audit found in code (CAIRN-846):
  - `scripts/recovery_model_report.py` now reads `request_control_sweep`
    actions, which the store records without a request id. One sweep
    previously failed the whole report.
  - `claude-config`, `codex-config` and `opencode-config` forward an explicit
    `--client-harness` into the generated `mcp` command. They add no label of
    their own.
  - OpenCode's native `cairn_edit` accepts `set_sections`, as the MCP tool
    does. Run `cairn opencode-install --replace` to install the new adapter.
  - `--help` on commands without a written help topic (`serve`,
    `opencode-install`, `conflicts` and others) prints the flag list and exits
    0. Store-backed commands still need a reachable store first.
  - Help text corrections: the `serve` synopsis names
    `--semantic-rust-config`, `agent clients --limit` states 1 to 128, the
    `recall-observation` example uses an accepted stage, and
    `cairn_prepare_note` describes both inspection policies.
- Ran the full Go, Python and integration suites to completion on an idle
  host and fixed what was red (CAIRN-846):
  - The Go lifecycle start hook now matches the Python one on a skipped empty
    recall: no `duration_ms`, no recall or budget files on a disabled binding,
    and the same invocation-trace outcome.
  - `scripts/check_effective_recall_deployment.py` reads the banner texts from
    the checkout and compares rendered output with what the checkout's engine
    emits, so it no longer reports a current deployment as stale after the
    default recall view changed to `compact/1`.
  - OpenCode's native `cairn_pull` accepts `force`. A parity test now compares
    the argument names of every tool the adapter shares with the MCP server.
  - Fixtures that start `opencode run`, `claude --print` or `agy --print`
    give the child `/dev/null` as stdin; an inherited open pipe made
    `opencode run` wait until the fixture timed out.
  - The Hermes installer passes `--client-harness hermes`, and the client
    setup guides pass each harness's label.
  - `scripts/recovery_model_report.py` enforces the store's attempt-id rule
    per recovery action and has a separate `--max-actions`.
  - Updated 161 tests that still expected behavior changed on 2026-11-25
    (`client_generated_at` in observations, the `compact/1` default view,
    skipped empty startup recall, default capture observations, the reconcile
    backoff).
- Restored further tests the cleanup removed in error: eight store
  coordination tests in `core`, the Codex wake-join and socket probes, and the
  Agy Stop decoder check.
- Restored tests that the 2026-11-25 cleanup removed in error: the three
  semantic worker acceptance tests with their strict comparison runner, and
  the semantic index transition fixtures with `check_semantic_transition.py`.
  See [semantic worker comparison](docs/semantic-worker-comparison.md).
- Aligned tracked Markdown documentation against current source and
  [decision 0023](docs/decisions/0023-repository-holds-current-contracts.md):
  removed 23 obsolete Markdown pages and 4 verification JSON snapshots
  (retired Python semantic worker docs, deprecated Striatum and experimental
  debit docs, dated non-CAIRN-301 verification records, 4 shipped plans, and
  `tests/fixtures/work_advice/README.md`), merged `docs/claude-code.md` into
  [Claude Code MCP](docs/mcp/claude-code.md) and relay connection policy into
  [multiple machines](docs/multi-machine.md), updated stale flags/paths/routes
  and reconciled the `docs/` indexes (leaving `253` tracked `.md` files: `5`
  root, `233` under `docs/`, and `15` module/fixture READMEs). Read a removed
  file with `git show 20876e1d:<path>` (CAIRN-842).
- Audited the test suite and removed 114 extraneous files whose subjects were
  retired, uncalled, or test-tooling-only: `internal/experimentaldebit`,
  `experiments/transportbench`, retired Python-vs-Rust semantic comparison and
  S-05 transition harnesses, uncalled `core/` roadmap/symbol-diff slices,
  opt-in trial/scale/panel-fixture probes, 9 test-of-test-tooling Python
  modules, one-off probe/trial scripts, and historical schema-078/079 advice
  and version-skew checks (leaving `507` root `*_test.go` files and `173`
  `scripts/test_*.py` modules with `2,615` `unittest` cases; CAIRN-301 files
  left untouched). Read a removed file with `git show 6479a8dd:<path>`
  (CAIRN-842).

## 2026-11-25

- `git-land` no longer moves `main` from underneath a checkout. A landing made
  while the checkout holding `main` had uncommitted edits used to move only the
  ref; that checkout then showed the landed changes as its own reversals, and
  its next commit reverted them without an error. git-land now fast-forwards
  that checkout with git, keeping uncommitted work that does not overlap, and
  otherwise leaves it untouched and behind `origin`. Local `main` is never
  moved backwards or off unpushed commits. The JSON result gained
  `trunk_status`, `trunk_worktree` and `trunk_detail`, and `worktree_removed`
  now reports whether the worktree is gone. With `--no-push` or no `origin`, a
  landing that reaches neither `origin` nor local `main` fails and keeps its
  branch and worktree; it used to delete them. The Stop hook and `git-wt gc`
  now count a commit as landed when `origin/main` has it, so a local `main`
  that was left behind does not make landed work look unmerged. See
  [git integration](docs/git-integration.md#local-trunk-after-a-landing).
- The roadmap now states the kernel boundary (Cairn stores and delivers; it
  does not act), the open work by Plane item and the swarm view sequence
  (CAIRN-826).
- `docs/decisions/` gained an index and records 0004 to 0023. Records 0004 to
  0017 carry the decisions of the former JSON review receipts.
- Removed about 430 files of documentation exhaust: dated verification
  reports, the archived implementation and roadmap logs, the review receipts
  and the plans for shipped work. Read a removed file with
  `git show fe5743f8:<path>`. See
  [decision 0023](docs/decisions/0023-repository-holds-current-contracts.md).
- Removed 44 files that nothing called or cited: one-off retrieval and
  selector comparisons from September, the notification latency bench, the
  `experiments/live-latency` probe, the `trials/siwc` scaffold, three patch
  manifests and five dated reports. Read a removed file with
  `git show 75517cc5:<path>` (CAIRN-842).
- Removed the paired task-evaluation harness: the `trial_*` scripts and tests,
  the SDK process-owner trials, `trials/task-eval`, the weekly runner unit,
  `integrations/sdk-ipc` and the `test-sdk-*` Makefile targets. `make test`
  no longer runs Node checks. `scripts/trial-task-eval.sh` is now
  `scripts/with-disposable-postgres.sh` and requires `-- COMMAND`. See
  [decision 0024](docs/decisions/0024-evaluation-harness-removed.md).

## 2026-11-24

- `scripts/local-store.sh start` no longer fails with exit 7 on a host whose
  default `pg_config` names a PostgreSQL server without pgvector. A new store
  uses the newest installed server that provides the extension, and an existing
  store keeps its own major version; `CAIRN_PG_BIN` still overrides the choice.
- The retained-package unit census no longer refuses an owned `0755` retained
  source directory during its final readback after admitting it (CAIRN-745), and
  a changed retained source member reports `census pin changed` again.
- Retired the Python semantic worker. `scripts/semantic_rank.py`,
  `scripts/embedding_worker.py`, the FastEmbed installer path and the Python-only
  qualification tooling (S-01 reference/refusal audit, S-04R Python closure, the
  live Python/Rust indexed comparison and the real S-05 transition cases) are
  removed. The Rust worker is the only supported implementation; stage it with
  `install-semantic.sh --stage-rust`, which is now the installer's only mode.
  The `serve` worker flags still accept any executable implementing the worker
  protocol, such as a staged Rust launcher. No mode falls back to another worker.
- Added `cairn semantic-requeue`, an operator command that re-derives every current
  version under the selected embedding identity in place.

## 2026-11-17

- Added [development checkpoints](docs/development-checkpoints.md) for selected
  file digests, exact Cairn record versions and shared development evidence.
  The installable `cairn-development-checkpoint` command packs, inspects and
  displays these references without executing saved commands or creating task
  state. Declared findings and effects remain separate from observed availability;
  stale or unreadable sources do not imply completion.
- `git-land --evidence` compares optional development evidence against the final
  rebased candidate under the existing lock. Freshness remains advisory and
  separate from review outcome; missing tooling or malformed results report
  unknown. No mandatory evidence gate is enabled.
- Landing now refuses check commands that change HEAD or leave tracked/untracked
  files behind, including the final rerun after a concurrent trunk update.
  Cleanliness checks include untracked files hidden by Git display configuration.

## 2026-11-07

- Clarified the current Python lifecycle and semantic-worker implementation and
  the Go supervisor boundary. The architecture, status and roadmap now link to
  the hybrid transition requirements without treating documentation preparation
  as whole-unit qualification or production cutover.
- The quickstart uses a separate state directory and explains that `start`
  migrates an existing selected store. Deployment instructions distinguish that
  example directory from the service defaults. Backup instructions now state
  the Python 3.11 requirement for catalog checksums.
- Documented the limits of source-only example review and the four local
  documentation-check tiers. No setup examples or runtime qualification jobs
  were executed for these documentation changes.

## 2026-11-06

- Added [event admission policies](docs/event-admission.md) for topic fanout,
  recipient and collection backlog, and authenticated producer, profile-owner
  and collection rates. Policies default to disabled; observe mode provides
  bounded forecasts without debiting rate buckets. Enforce requires schema 084,
  compatible writers and current-generation closure reconciliation. Migrations
  080–084 add policy, reservation, refusal-diagnostic and rate state; see the
  [upgrade and rollout procedure](docs/operator/event-admission-rollout.md).
- [Closure reservations](docs/closure-reservations.md) retain separate capacity
  for exact replies and accepted wait notices. Pool assignment and quiet-notice
  delivery transfer accepted charges. Scheduled publications, operator reissue
  and stopped-delivery notices obey fresh admission; refused work remains
  available for the documented retry or recovery path. Topic publication commits
  its full snapshot or refuses it, and a committed UUID retry adds no debit.
- Admission failures expose safe dimensions and retry guidance through the
  [API](docs/reference/api-rest.md). Scheduler and stopped-notice diagnostics
  report warning fields when refusal counters cannot be written, preserving
  earlier committed progress and accepted outbox draining. Restore fencing
  resets retained rate buckets with a stable database-time refill anchor;
  new work waits for fresh closure reconciliation.
- Added a [bounded coordination guide](docs/guides/scoped-coordination.md) and
  overload, transfer, restore and native delivery fixtures. These verify local
  contracts; they do not enable an installed policy or establish model savings.
  CLI tests now isolate both their database route and API/token home; see
  [testing](docs/developer/testing.md).

## 2026-11-01

- Overlapping searches fail far less often. Compiles that expose the same note
  conflict by design, because that shared row is how lifecycle changes detect
  concurrent use. They now retry up to eight times with randomized backoff instead of
  four times with fixed delays. Three writers searching without pause went from about
  16% failures to about 2%, and eight writers 200 ms apart from 1% to none, at the cost
  of up to about 1.4 s of waiting under that saturation. See CAIRN-274.
- The API now logs one JSON line per refused operation (`event`, `operation`, `code`,
  `status`, never a message or request content), so failures that callers see one at a
  time can be counted with `journalctl --user -u cairn-api -g '"event":"refusal"'`.
- `cairn delivery-alerts` closes a work item when a complete scan no longer sees its
  condition, instead of leaving it open forever. A recurrence opens a new item.

- Candidate detail now has an operator-selected lifetime, so
  `retrieval_candidate` no longer grows without bound.
  `cairn candidate-retention` expires old receipts' evaluated-set rows in resumable,
  bounded batches; `cairn candidate-reclaim` rewrites the table online to return
  existing space. `explain`, `explain-page` and `recompile` refuse expired detail
  with `CANDIDATE_DETAIL_EXPIRED` (HTTP 410, exit 4) instead of an empty result.
  Receipts, seals, saved bytes, `record_use`, run-bound receipts and restore
  fixtures are retained. A note whose only references were expired read sets can
  now be deleted. Migration 074 adds the marker. See
  [candidate retention](docs/candidate-retention.md).

## 2026-10-27

- The CLI now reports ordinary coordination conflicts (`STALE_WORKER`,
  `WORKER_UNAVAILABLE`, `POOL_FULL`, `POOL_PAUSED`, `STALE_RESOLUTION`,
  `AGENT_BUSY`, `DELIVERY_ACTIVE`) and `FORGET_REQUIRED` with exit 4 and their
  existing diagnostic text. They previously fell through to exit 7 and a
  generic infrastructure error. HTTP classifications are unchanged. One shared
  table now supplies CLI exit/message policy, HTTP status/message policy and
  generated API error mappings; unknown CLI errors remain scrubbed.

- Codex native fixtures now share one app-server session module
  (`scripts/codex_app_server_session.py`) instead of five hand-written JSON-RPC
  clients and separate `turn/completed` loops. It owns matching, deadlines,
  interrupt, resume, the Stop-marker join and one refusal vocabulary; the
  wake-join fixture and the queue-trace watcher both classify through it. An
  in-process fake app-server tests the ordering rules without Codex. The compact,
  full-inbox, capture-observation, request-shape and remote code-mode probes use
  it; their assertions and receipts keep their wording. The remote code-mode
  probe now sends `initialized` as a notification, not a request with an id.
  The installed queue client and the installer's RPC closure are unchanged.
  A follow-up run against the installed codex-cli 0.164.0 passed the wake-join,
  capture-observation and request-shape probes and the three-notice full-inbox
  batch fixture (`check_agent_events.py` with `CAIRN_CODEX_BINARY`,
  `CAIRN_CODEX_ENTRY` and `CAIRN_CODEX_ROOT` set). A subsequent targeted
  integration run passed the compact notice, response and batch-admission
  scenarios and the single-notice full-inbox completion and stall checks.
  Its `CAIRN_COMPACT_STAGE` candidate came from the stager's synthetic account
  fixture, leaving installed configuration and trusted snapshot hashes intact.
  The single-notice callers now explicitly use Carol, matching the token that
  registered their session; the default Bob role could not claim that inbox.
  These runs use scripted local responses and do not measure provider usage
  or live-model usefulness. `/opt/codex-bin` is the in-sandbox mount point, not
  a host path; the fixtures bind the npm package's native binary there.
- One task-evaluation attempt now runs through `scripts/trial_attempt.py`: the
  agent command reads its flags once into a typed execution profile, a provider
  adapter (Claude, Codex, or an inert local actor) owns the launch, and one
  builder each writes the completed and the failed attempt's row. `run_agent`
  shrank from 459 lines to a delegating adapter and no longer branches on five
  attributes attached to the argument namespace. The whole capture, custody,
  grading and record path can now run without model quota through the inert
  adapter, which only an explicit `provider` argument can select. New
  `agent --execution-profile PATH SHA256` accepts the same flag values as a
  pinned document. Records, files and argv are unchanged. The weekly runner's
  pinned harness commit is unchanged: it keeps running its exported harness with
  flags until an operator pins a new commit, and no real-account re-verification
  of this change was performed.
- The compiler now parses a sealed ranking identity such as
  `binary-idf-scope-recency/6` once, into a declared channel, outer tier,
  tokenizer generation and IDF evidence flags, instead of re-deriving each
  property from the version number in separate places. Every sealed identity
  renders byte-identically; retained packages, seals and replay are unchanged,
  and a test proves the new table against the historical enumerations.
- Operator JSON commands that share an agent API operation now run the
  localapi catalog entry itself instead of a second binding in the command
  switch, so request limits and decoding cannot drift between the operator
  CLI and the API. `capture-evidence` with a JSON request accepts the same
  8 MiB envelope as `agent evidence`; it was bounded to 128 KiB before.
  Operator-only commands (authority, policy, proposals, restore and recovery
  administration) use the same table shape and stay outside localapi. See
  [structured command examples](docs/commands.md).
- Every `cairn agent OPERATION --help` now works offline. Operations without a
  hand-written topic describe their request fields, response type, limit,
  retry class and remote policy from the catalog entry.
- The CLI no longer carries a test-only copy of the delivery attention and
  starvation evaluation; `coordination-review` and `delivery-alerts` keep
  using the core implementation, which now has its own tests.

- Delivery and native-attempt transitions in core now have one owner
  (`core/delivery_transitions.go`): lease, renew, release, fail, settle and
  attempt open/finish, plus the hold predicates, replace the per-file SQL that
  had drifted into four column-set variants. Behaviour is unchanged except that
  the recovery ledger now also records operator cancellations (`work_cancel`),
  stopped-inbox retirement (`stopped_inbox_expiry`) and request-control or wake
  expiry (`request_control_sweep`); schema 073 widens the ledger's action kinds
  and lets sweep rows omit a request id. Upgrade note: deploy the binary and
  `scripts/recovery_model_report.py` together, since the report validates the
  action/outcome pairs it accepts.
- The native session record's attempt lifecycle has one owner
  (`native_session.py`, a new bundle member): intent, claim, batch handoff,
  lease renewal, release, turn-end settlement and retirement are transitions
  with offline table tests, and the transcript-proof recovery verifiers settle
  through the same transition instead of re-spelling it. Nothing on disk
  changes; see [the native session record](docs/native-inbox.md#the-native-session-record).
- Lifecycle hooks share one admission decision (`hook_admission.py`, a new
  bundle member). Memory, coordination and bound inbox recall previously kept
  separate environment guards, account-home checks and privacy-marker walks
  that disagreed: a `.cairn-no-memory` marker above a Git root silenced
  coordination but not memory. The one rule now walks the working directory,
  an explicit project directory and every directory above them; see
  [privacy markers](docs/native-inbox.md#privacy-markers-and-hook-admission).
  Existing installations keep their behaviour until an explicit complete
  bundle upgrade.
- Integration fixtures share one disposable host module
  (`scripts/disposable_host.py`): cluster precondition, database creation and
  migration, identity staging, API startup with fixed failure classes, one
  envelope contract, a hook-owner harness, and teardown of only the processes
  a fixture started. `scripts/test-postgres.sh` is now a runner: each
  disposable fixture owns a database named after it, the panel loop reads the
  controller's workflow registry, and `CAIRN_TEST_ONLY='<glob> ...'` runs
  selected fixtures during development. `scripts/run_notice_watcher_probe.sh`
  no longer creates the fixture database itself. See
  [disposable fixture hosts](docs/disposable-fixtures.md). This changes the
  test procedure only; installed binaries and hooks are unchanged.

## 2026-10-26

- Lifecycle installers now stage the complete implementation and validate its
  files before loading helpers. Installed hooks no longer depend on a development
  checkout or silently select an older ledger implementation. Bound inbox recall
  requires an explicit upgrade to the version 2 binding with complete bundle pins;
  the memory engine's caller-origin digest keeps its existing meaning. Reinstalls
  preserve custom state paths and refuse to replace code used by an enabled inbox
  binding. See [lifecycle bundles](docs/lifecycle-bundles.md) for the drain,
  validation, and rollback procedure. This source change does not update running
  installations.
- Native Codex fixtures now require successful structured replies with exact
  source and settlement fields. Matching text inside an error cannot confirm a
  source read or handled delivery. Independent Store checks still verify the
  delivery identity and attempt count.
- The native wake probe now observes the queue module actually loaded by the
  installed lifecycle bundle. Both probe modes require a connected queue receipt,
  native item, hook and Store attempt, plus successful watcher and runner exits.
  Missing observer evidence can no longer produce a successful probe result.

## 2026-10-24

- Selected capture can report opt-in, bounded usage and outcome observations
  (CAIRN-215). The hook keeps a session and capture-snapshot hash, call and
  hook durations, configured and reported model names, provider token fields
  and reported cost when available. `cairn agent capture-observations` gives a
  local-profile history separate from the latest `last_capture` state. The
  setting is disabled by default and reporting failure cannot change note
  writes or capture markers. Installed bindings need the updated API and hook
  before the setting is enabled.
- A shadow capture-admission field marks only a confirmed snapshot followed by
  text equal to complete Cairn automatic wake messages (CAIRN-222). It records
  a candidate in the opt-in capture history while still running the selector
  and writes.
  No new skip policy is enabled; useful-work and total-cost acceptance remains
  pending metered correction and handoff outcomes.


## 2026-10-22

- The bound inbox bridge now compacts each session's grant ledger when an
  admitted delivery writes its grant (CAIRN-186). One long-lived session's
  ledger had reached 835 KB, and every wake rewrote it with two fsyncs while
  holding the shared session lock. The newest 64 grants, the active and
  launcher-task grants, grants with pending required context and grants naming
  the live attempt stay whole; older grants fold into short digests that keep
  the bridge's repeat-delivery check, capped at 4096 digests. Activation
  decisions keep the newest 64. Recovery evidence for the held attempt is
  unchanged. Existing ledgers shrink on their next admitted delivery.
- A bound inbox wake no longer refuses when the host is loaded and the
  required-memory lookup takes longer than about four seconds (CAIRN-187). The
  required lookup and its one retry now have an eight-second window inside the
  12-second bridge deadline, ending at least three seconds before it so lease
  renewal and the grant writes still fit, instead of the five-second recall cap.
  After a slow lookup the task-source read and optional recall get up to two
  more seconds within that window and otherwise degrade as before. The lookup
  stays required: when it cannot finish, the wake is refused with the same
  diagnostics, and no grant is written.

## 2026-10-21

- `coordination-review` attention now reports `starved_sessions`: online
  sessions whose pending work is older than 30 minutes while busy or 10
  minutes while idle with no recent handled delivery, and leased or held
  deliveries older than an hour with no open tool call. Each item gives the
  session, count, oldest age, last handled time and a diagnosis. Existing
  attention groups and suppression are unchanged. The new
  `cairn delivery-alerts` command applies the same detector across bounded
  pages and, with `plane_project`, creates one deduplicated Plane work item per
  new condition; it takes no recovery action. A ten-minute user timer ships in
  `deploy/` and is not enabled.
- Operators can review and expire deliveries stranded on explicitly stopped
  sessions with `cairn stopped-inbox-expire`. A dry run classifies every
  unresolved delivery by consumer and lists what would fail. Applying it to
  reviewed session UUIDs fails their pending deliveries with code
  `consumer_retired`. Offline, recently stopped, live and replaced sessions,
  topic subscriptions, pools and profile inboxes are never selected. Held,
  leased and successor-granted deliveries are retained. Migration 063 permits
  the new control code. Nothing is replayed; publishers see the code and can
  reissue.
- Bound inbox recall no longer caps each required-memory lookup attempt at two
  seconds. An attempt may use the remaining five-second recall time except a
  one-second reserve, so a slow lookup under host load can complete instead of
  refusing the delivery. The reserve gives a hung first attempt one retry, or the
  task-source read and optional recall time after a slow success. The overall cap,
  outer hook deadline, read identity and refusal diagnostics are unchanged.

## 2026-10-19

- Bound inbox recall retries one transient initial required-memory lookup with
  the same request ID inside its existing deadline. Repeated or permanent
  failure still refuses delivery; inbox claims and task effects are not retried.

## 2026-10-18
- Native MCP and OpenCode history reads accept an explicit output allowance for
  whole historical notes beyond the automatic default. Exact-version reads keep
  their existing scope and access checks; omitted budgets preserve the default.
- Memory hooks now explicitly let the task model exceed automatic recall byte
  and call limits when more context is needed, without asking for approval.
  The model states the need and starts a new receipt with a larger declared
  budget. Available context, tool ceilings and explicit user limits still apply.
  Inbox notice/response and source fallback cues use the same automatic-limit
  distinction as ordinary recall.
  See [whole source allocation](docs/inspection-allocation.md).

## 2026-10-09

- Full handoff reads can use an explicit budget beyond automatic lifecycle recall.
  `inspection_policy: "first-fitting-whole/2"` uses `cairn.memory-budget/4` and reserves the
  remaining declared room for pulls. Existing receipts keep their original limits.
  MCP and native OpenCode keep the 32,000-byte search default and accept larger
  explicit input room up to `--max-tokens` / `max_tokens` (default 1,000,000).
  The hook cue permits task-requested reads beyond automatic recall's byte and
  call limits. See [whole source allocation](docs/inspection-allocation.md).

## 2026-10-05

- A failed lifecycle recall now keeps two optional fixed fields in its local
  `last_recall` status, recorded from the original failure.
  - `error_code`: a fixed failure category from an allowlisted CLI status or a
    locally detected timeout or command-start failure.
  - `error_reason`: the local check that failed, such as a nonzero command exit,
    invalid JSON, the output limit, a start failure, an unconfirmed result, or an
    unexpected search status or destination.
  Unknown values are omitted, and the next recall clears both fields. No message,
  stderr or provider text is kept. A reason names a check at the shared command
  transport, not an operation; a local `TIMEOUT` stays ambiguous between a command
  timeout and budget exhaustion. Exceptions, hook output and exit, the recall
  observation and its `error_class`, the API, locking and budgets are unchanged.
  This is a source-only diagnostic: installed hooks are unchanged until a new
  rollout installs this engine. It classifies a recurrence; it makes no claim
  about recall usefulness and does not explain earlier failures.

## 2026-10-02

- Source-opening receipt binding is now off by default and enabled per
  authenticated profile (S1/S2/S4 of the rollout plan). `cairn serve` reads
  `CAIRN_SOURCE_OPENING_BINDING` once at start, a comma-separated list of exact
  profile principals with no leading or trailing whitespace in each entry; unset
  or empty binds none, and a malformed
  list or a principal that is not a configured identity stops the server at start
  rather than enabling a partial or wider set. It is not an `identities.json`
  member, so an older binary still starts on the same files. Changing it needs a
  restart. Agent-session requests follow the authenticated profile; the operator
  CLI and embedding hosts bind nothing unless they set `core.Channel.SourceOpeningBinding`
  themselves. Ranking, selection, budgets, the reader guard, `426` behavior,
  explicit `opening_bytes` and every existing receipt are unchanged; with the
  setting off a receipt holds exactly the bytes the build before the feature
  wrote. The version response gains the separate optional
  `source_opening_capabilities` (`reader_guard`, and the authenticated principal's
  `receipt_binding`), the client diagnostics header gains an optional
  `reader_capabilities.source_opening`, and `cairn_client_info` and `cairn clients`
  report them; a missing or unrecognized declaration stays unknown, never ready, and
  `retrieval_capabilities/1` is untouched. The documentation now states that
  disabling binding does not make an older binary safe once a receipt has been
  bound (retained packages outlive the 15-minute live handles), the restart
  semantics, the principal granularity and the reader-readiness conditions.
  Passing checks do not show that openings improve relevance or that any
  deployment is ready. See [source openings](docs/note-span-openings.md).

- A Claude channel wake refused after claim and before any bridge grant no longer holds its delivery
  forever. The hook settles that attempt as `turn_ended` (the store records `processing_failed`, never
  replayed), only when the bridge ledger proves no grant and the prompt was not joined; otherwise it keeps
  the hold and records a fixed-vocabulary `wake_refusal_diagnostic`. `coordination.py recover-refused-wake`
  can later settle a refusal the hook itself recorded as held, under the same checks. It does not accept
  caller-written evidence. `recover-native-refused-wake` settles an attempt stuck before the repair from
  three pinned Claude Code operational records (enqueue, dequeue, hook refusal), using a binding-derived
  session file and the exact observed record shape.

## 2026-10-01

- The Python lifecycle memory module now reports its own origin on the existing
  `CAIRN_CALLER_DIAGNOSTICS` channel (CAIRN-114, producer only): its `Memory.call`
  operations and `recall-observation` report declare `component:
  "lifecycle-memory"`, `basis: "reported"` and, when its one `.py` source is
  readable, regular and at most 1 MiB, an `implementation_id` that is that source's
  full lowercase SHA-256, so `cairn clients` can tell a hook artifact from the Go
  CLI that executes. The ID is a source snapshot taken once when the module is
  initialized (an import, a script run or the bound inbox engine's pinned bytes),
  not loaded-code attestation; a missing, oversize, nonregular, bytecode-only or
  concurrently changed source leaves it absent. Inherited caller declarations are
  replaced or discarded in a copied child environment; arguments, bodies, request
  UUIDs, retries, credits, deadlines, hook output and recall telemetry are
  unchanged, and the selector, coordination and watch callers are not relabeled.
  No receiver, header, schema, database or installer change. Installed hooks keep
  reporting nothing until reinstalled. This is not a client census, stale-release
  detector or updater, and does not complete CAIRN-114. See
  [observed clients](docs/client-observations.md#python-lifecycle-memory-origin).

- Add `cairn adopt-context RECEIPT_UUID RUN_DIRECTORY`, an operator command that
  brings one historical run's `context.txt` into managed forgetting (CAIRN-15).
  It accepts only a finished run of the invoking channel with a retained,
  seal-verified package, a private local canonical run directory named by the
  receipt, and a file whose bytes equal that package. It locks the directory,
  checks the adoption read-only before touching anything, then creates a private
  ownership marker and records ordinary `managed_context` custody marked
  `adopted` with the file size, identity and modification time observed now
  (migration 059). It records no launch, delivery or outcome, never changes
  `context.txt` or `outcome.json`, and refuses mismatched, unsafe, conflicting,
  restore-paused, pre-fence or forgotten cases without side effects. Identical
  retries and interrupted adoptions resume; the adopted file is then inventoried
  by `preview-delete` and removed by `purge-deletion` like a registered one. No
  scanning, bulk, remote or moved-copy adoption. See
  [managed context files](docs/managed-context.md#adopting-a-historical-context-file).

- Record per-prompt recall latency and selector cost in `use-report`. The
  lifecycle hook (shared by Claude Code, Codex, OpenCode and Hermes) reports each
  invocation through a new authenticated `recall-observation` operation: status,
  elapsed time, search/selector/pull time and counts, each selector call's model,
  token usage and provider-reported cost, and injected bytes. `use-report` shows
  the latest report per receipt and daily per-harness rollups (median, p95,
  total, known/unknown counts; cost totals only from reported costs). Unobserved
  values stay null, never zero, and a missing report is unknown. Latency stays
  separate from delivery, usage and outcome. Reporting is best effort, bounded to
  one second, metrics only, and opt-out with `recall_observations: false`;
  migration 058. Installed hooks are unchanged until reinstalled. See
  [recall latency and selector cost](docs/use-outcome-loop.md#recall-latency-and-selector-cost).

- Add a principal-scoped, volatile view of declared client implementations.
  The CLI and MCP facade attach an optional, bounded, transport-only
  `Cairn-Client-Diagnostics` header (their own build, surface, an explicitly
  configured harness label, retrieval support and an optional allowlisted caller
  origin); the authenticated API records it in memory only after authentication,
  in cohorts per principal, machine and validated declaration, kept 24 hours
  after last contact with at most 128 cohorts per principal and 1,024 overall.
  `POST /v1/clients` and `cairn clients` list only the caller's own cohorts
  (limit 1-100), never refresh them, and mark partial views, evictions,
  missing, invalid and unrecognized declarations. A declaration is a reported
  claim: it cannot change admission, bodies, retries or identity. No SQL, no
  persistence across restarts, no process counts, no release ordering, no
  Python origin producer yet. See [observed clients](docs/client-observations.md).

- The busy-turn inbox cue no longer waits for the presence watcher's next
  30-second refresh. At each Claude/Codex `PostToolUse` and OpenCode tool
  completion the hook makes one bounded (0.5-second) lookup through the existing
  read-only `session-inbox-pending` operation and cues only new arrivals; an
  unchanged or shrinking backlog stays silent. Process, execution, account,
  workspace opt-out and wake-context guards run before the lookup, and a changed
  execution voids it. A failed or malformed lookup omits the cue without cached
  fallback, tool output is unchanged, and concurrent callbacks skip rather than
  repeat one arrival's cue. The cue still never claims,
  acknowledges, renews, wakes, releases or cancels anything. Tests use disposable
  fixtures only; the live next-tool-call demonstration in Claude, Codex and
  OpenCode is still pending, so CAIRN113 is not closed. See
  [the cue contract](docs/native-inbox.md#waiting-work-cue-during-long-turns).

## 2026-09-30

- Diagnose an exact native refusal for a missing retained Codex queue item as
  requiring reconciliation. Keep the delivery marker and stop retrying that
  item; absence never authorizes replay or proves whether it was admitted.
  The existing API reports `wake_retained` / `refused`; protected host state
  retains the specific reason. See [delivery health](docs/delivery-health.md#missing-retained-codex-queue-item).

- Add a bounded operator path for larger restores. Recovery comparison and
  reapplication stage the complete expectation union in PostgreSQL and consume
  one record/page at a time. `recovery-export --directory DIR` publishes a complete
  immutable bundle; directory inspection validates its streamed manifest and all
  parts. Ordinary failures clean only the current staging output, and a crash
  leaves an unpublished staging directory. Existing destinations are preserved.
  Checkpoints retain immutable member rows with unchanged canonical digest bytes;
  `checkpoint --header` exposes an explicit bounded summary, while legacy complete
  responses retain their size refusal. New readers accept old inline checkpoints;
  old readers refuse new storage schemas, including empty checkpoints. Rebuild
  pages, source adoption retries, missing-set obligations, current-root admission,
  late-fault detection and delivery fencing remain in force. Disposable PostgreSQL
  tests cross the former 10,000-entry ceiling and the legacy collector budget.
  See [the operator continuation](docs/restore-admission.md#stores-beyond-one-recovery-record)
  for bounds and remaining source-freshness/operational limits.

- While an OpenCode request cancellation is pending, the presence watcher now
  repeats only that cancellation step every 2 seconds instead of waiting for its
  next 30-second cycle. This configures more frequent observation of the pinned
  turn stop and clear-scan reconciliation; real cancellation latency has not
  been remeasured. The faster pass does no heartbeat, renewal or wake work, skips
  sessions whose native process is gone, and leaves all confirmation rules
  unchanged. Idle cadence is unchanged, and the first cycle after `work-cancel`
  can still take up to 30 seconds. See [request controls](docs/request-controls.md#native-interactive-cancellation-opencode-trial-gate).

- The coordination installer's `--no-herdr` installs an OpenCode idle-wake
  binding through the native bridge without Herdr, with required `--no-service`,
  so a scratch `--settings`
  directory (such as the request-cancellation trial's) no longer needs a
  hand-edited binding. It skips the Herdr executable and integration checks,
  writes only `--settings` and `--root`, and records `idle_wakeup: true`. Without
  the flag, the installer's OpenCode behavior is unchanged. See
  [native presence adapters](docs/agent-sessions.md#native-presence-adapters).

## 2026-09-29

- Operator `work-cancel` also closes a response, notice or note that was never
  claimed, such as one addressed to an ended conversation. It records the same
  operator cancellation; claimed deliveries remain for their consumer to
  acknowledge. See [request controls](docs/request-controls.md).

## 2026-09-28

- Lifecycle semantic discovery can inspect later ranked pages before choosing
  bodies to verify. It retains the recall deadline, input/output bounds and
  independent receipt credits; paging expands candidate reach, not authority
  or a claim of task success.

- New persistent semantic searches interleave bounded lexical and dense ranks,
  so a strong match from either channel can surface without an overlap bonus.
  Versioned packages preserve historical reciprocal-rank replay and the existing
  eligibility, required-context and conflict rules. Candidate exposure still
  requires an applicability check; no task-success improvement is claimed.

- Lifecycle installers now enable semantic candidate discovery by default and
  check a bounded lexical/semantic shortlist with one applicability decision.
  Weak shared vocabulary, file hints and project labels alone no longer inject
  optional bodies on that route; an unavailable verifier omits them. Reinstall
  hooks to activate the new default. A follow-up caps aggregate selector input,
  starts its allowance after bounded pulls without extending the recall deadline,
  and restores the tested sorted query after ranking diagnostics rejected the
  natural rewrite. A second follow-up admits bodies from up to ten previews per
  search while enforcing each receipt's four pull credits independently; an
  exhausted lexical receipt cannot suppress a fresh semantic receipt. Live task
  benefit remains unmeasured.

- Lifecycle recall now inspects a bounded shortlist of current optional bodies
  before injecting one, so a stale, irrelevant or oversized first candidate does
  not hide a later usable note. Search inspection room is larger while final
  per-installation context limits and required instructions remain unchanged.
  Semantic fallback can check later candidates within one time allowance.

- Hermes cancellation waits up to 30 seconds for native process-tree cleanup.
  The previous four-second response window could expire during Hermes's two
  shutdown grace periods; uncertain outcomes still must not be resent.
  Integration fixtures now select the requested checkout's dependencies and
  exercise either the current TUI loop or the older loop, preserving both lanes.

- Removed the skill router (owner decision after ending the router-only
  skills trial on 2026-09-27). The lifecycle engine no longer loads or calls
  `skill_router.py`; the OpenCode plugin no longer carries routed skills; the
  Claude Code, Codex, OpenCode and Hermes installers no longer copy or
  configure it; `docs/skill-router.md`, its tests and its live check are gone.
  The per-installation `context_bytes` budget stays; it belongs to memory.
## 2026-09-27

- The skill router is now opt-in: the Claude Code, Codex and OpenCode
  lifecycle installers copy it but leave it off unless run with
  `--skill-router` (replacing `--no-skill-router`). The router was removed on 2026-09-28.
- Request status and operator review include delivery-health diagnoses, separate
  from session presence. The lifecycle watcher reports bounded current host
  observations tied to a session execution; missing or stale data stays unknown.
  Operator review accepts an opt-in attention summary with changed-condition
  suppression and explicit partial-page coverage. This performs no recovery or
  replay. Migration 055 stores current observations; installation and owner
  noticeability remain separate from source validation. See
  [delivery health](docs/delivery-health.md).

## 2026-09-26

- Claude channel wakes work again. Since 2026-09-25, Claude Code (observed on
  2.1.282 and 2.1.283) negotiates the sessionless MCP revision (2026-07-28)
  when a server offers it, and on that revision it skips every channel
  notification. The bridge
  still answered `written`, so from 2026-09-25 each wake to a flagged Claude
  session was silently dropped. The flagged session also refuses ordinary
  prompt claims, so its inbox stalled until someone restarted it. The
  `cairn-events` bridge now refuses `server/discover` like a pre-2026 server,
  so Claude falls back to the legacy handshake, and it registers only after
  `notifications/initialized`. Running Claude sessions keep their old bridge
  until they relaunch or reconnect `cairn-events` with `/mcp`; a killed bridge
  is not respawned. See
  [native inbox delivery](docs/native-inbox.md#claude-channel-activation-and-selection).

## 2026-09-24

- The lifecycle context budget is now set per installation (`context_bytes`,
  12,000 bytes by default). The Claude installers set 9,500, because Claude
  Code keeps only about 10,000 characters of hook context and silently cut off
  larger memory recalls. The skill router uses the same budget. Rerun
  `scripts/install-claude-hooks.py` to apply it.
- Migration 050 records a worker killed by a signal the runner did not send
  as `signaled`, with the signal number. Before, such a worker appeared as
  `exited` with exit code -1. `cairn run` exits with 128 plus the signal
  number. Run status reports the new `signal` field. See
  [run status](docs/run-status.md#signal-terminated-workers).
- The lifecycle hook can route each owner prompt to one skill. It asks
  the configured selector to choose from the skill catalog and injects
  a hidden skill when confidence is at least 0.70. Visible skills stay with the model. Claude Code, Codex and
  OpenCode installers enable it by default; `--no-skill-router` leaves it
  off. Council paths, slash commands and `.cairn-no-memory` are refused before
  any request. See the skill router notes (removed 2026-09-28).
- Claude Code delivers about 10,000 characters of hook context and drops the
  rest, below memory's 12,000-byte budget. The router keeps its own
  injection under 9,500 characters with memory included.

## 2026-09-23

- Idle-draft and busy-turn trials covered native queue delivery in Claude,
  Codex, Hermes and OpenCode. The drafts survived without submission.
  Agy's terminal route and sub-second keystroke races were outside the trials.
- Use `--dangerously-load-development-channels=server:cairn-events` (the `=`
  form). With a space the variadic flag also consumes a following prompt.
  Refusal text, installer hint and docs now say so.
- The Codex launcher accepts Codex 0.156's `--no-daemon`; it no longer fails
  with "--no-daemon cannot be used with --remote".
- The Hermes engine-timeout test no longer fails intermittently under load.
- Codex can use the same lifecycle memory as Claude Code. Install it with
  `scripts/install-codex-hooks.py`: retrieval runs at session start and on each
  prompt, and checkpoints are captured at compaction and in the background at
  Stop. See [Codex lifecycle memory](docs/codex-lifecycle.md).
- The Hermes coordination plugin no longer leaves `/tmp/cairn-hermes-<pid>.sock`
  files behind, and it does not block startup on an unresponsive existing socket.

## 2026-09-22

- Claude channel wakes are now admitted by detecting the live process's launch
  flags instead of a hand-maintained conversation list. A Claude process not
  launched with `--dangerously-load-development-channels server:cairn-events`
  (or `--channels` naming it) keeps ordinary turn-boundary delivery, so
  `claude_channel_dir` can be enabled per account without suppressing delivery.
  The optional `claude_channel_sessions` list remains an additional restriction;
  `claude_channel_server` overrides the expected server name.
- The presence watcher logs once per delivery and reason when a ready delivery
  has no automatic wake transport, instead of returning silently. See
  [native inbox delivery](docs/native-inbox.md).

## 2026-09-16

- Native Codex queue claims now bind an exact delivery and native turn with
  migration 048. Owner prompts cannot acquire that queue's work, and changed
  readiness cannot redirect a delayed wake to another request. Interactive
  cancellation remains unimplemented.
- Wake cleanup rechecks the final unit state when systemd's stop command fails,
  covering units collected after their deadline. Unconfirmed cleanup retains
  the hold.
- Basic automatic wakeup exchanges passed across both Codex and both Claude
  accounts, Agy, OpenCode and Hermes. The account report
  retains earlier failures and separates this coverage from remaining draft
  preservation and interactive cancellation work.

- Claude wake workers clear an earlier rate limit when the terminal API error
  reports another or missing HTTP status. An installed-native loopback probe
  reproduced the stale classification and verifies slot health after recovery.
- Agy wake workers recognize selected native rate-limit results. Step ordering
  prevents an old 429 diagnostic from suspending a recovered account; partial
  timeout results remain separate from task success. Recovery stays explicit.

- Codex wake workers recognize the installed CLI's subscription-limit diagnostics
  and suspend the owning slot. Displayed reset times remain informational;
  recovery stays explicit. Native loopback probes cover Plus/Pro variants.

- **Collect explicit replies.** Migration 047 adds response groups with fixed
  recipients, correlation, deadlines and all/partial policies. Duplicate, late
  and unmatched replies remain observable; current result availability stays
  separate from historical collection state. See [the contract](docs/response-groups.md).

- **Control request lifetime.** Migration 046 adds admission expiry, managed task
  deadlines and operator cancellation. Completion and cancellation have one
  durable winner; process holds remain until the supervisor confirms termination.
  Interactive/native hard stops remain unsupported. See [the contract](docs/request-controls.md).

- **Schedule one-shot publication.** Migration 045 retains due times, stable
  occurrence IDs, misfires and cancellation of unpublished intent. Concurrent
  scheduler ticks commit one event and its fanout together; restore fences
  pending intent for review. See [the contract](docs/event-scheduling.md).

## 2026-09-15

- **Register continuing agent sessions.** Store-assigned UUIDs and `agent-N`
  display names identify conversations with scoped inboxes; harness, model,
  project and selected task remain reported metadata. `cairn agents` adds
  `register`, `context`, `list`, `heartbeat` and `leave`, backed by the
  `agent-register`, `agent-context`, `agent-directory`, `agent-heartbeat` and
  `agent-leave` API operations. Apply migration 037 and update CLI/API together.
  Registration alone does not install presence or native delivery adapters.
  [Identity, commands and recovery](docs/agent-sessions.md).

- **Separate launch slots from accounts.** Ordinal wakeup bindings
  separate each worker's profile from the account used to launch it.
  Existing inboxes retain their history.

- **Enable the remaining wakeup profiles.** Codex, Claude Code and Agy use
  the same supervised fresh-worker path. Existing interactive settings are
  preserved.

- **Wake fresh agents for durable requests.** Owner-configured OpenCode and Hermes
  bindings poll their inboxes and launch systemd-managed workers. Durable attempts
  hold deliveries across lease expiry, link runner receipts, and reconcile stopped
  process groups before another launch. Explicit completion is required; uncertain
  execution is not replayed. Apply migration 036 and update CLI/API together.
  [Contract and installation](docs/agent-wakeups.md).

- **Deliver durable agent notifications.** Direct inboxes and topic subscriptions
  use PostgreSQL-backed polling, exact source versions, expiring leases and
  retry-safe publication. Atomic completion saves one result with its handling
  record. Event history, status and counters remain available after restart;
  restore fencing invalidates old leases. Upgrade CLI and API together and apply
  migration 035 after a backup. Provision named hosted profiles for distinct
  inboxes. [Contract and commands](docs/agent-event-fabric.md),
  verification.

## 2026-09-13

- **Connect Hermes CLI and messaging gateways to shared memory.** The native
  provider adds bounded ambient recall, selected completed-turn capture and
  compaction checkpoints. Explicit tools use the existing hosted MCP profile;
  native Hermes memory and task-model settings remain available. Install the
  Python provider and restart Hermes; no API upgrade or migration is required.
  [Setup](docs/hermes-lifecycle.md) and
  verification.

- **Repair the ultrareview findings.** Top-level help prints text; runner cleanup
  errors preserve outcomes and recovery requests. CLI `list` accepts `--limit`
  and `--offset`, and `impact` accepts `--offset`. Missing conflicts and invalid
  inspection inputs have consistent error codes; new refusals retain candidate
  totals. Tight search responses keep structured pull arguments while omitting
  redundant shell commands. Update the CLI and API; no database migration is
  required. Verification.

- **Make lifecycle memory selective and continuous across agents.** Claude and
  OpenCode use file/error hints, omit weak matches, retain bounded context and
  avoid repeating unchanged capture. Reusable notes update separately from named
  workstream checkpoints. Native OpenCode continued the same handoff written by
  Claude. Install/update the Python hooks and optional OpenCode plugin; no store
  migration or API upgrade is required. [OpenCode setup](docs/opencode-lifecycle.md),
  verification, and Codex/Agy assessment.

- **Recall and checkpoint memory at Claude lifecycle boundaries.** Optional user
  hooks inject bounded memory on startup, submitted tasks, resume and compaction.
  Before compaction or exit, a tool-free model call selects a concise checkpoint
  for the existing authenticated store. The installer preserves other settings;
  no binary or database upgrade is required. [Setup and limits](docs/claude-lifecycle.md).
- **Save useful memory proactively across agents.** The deployed Cairn skill now
  includes owner corrections, decisions with reasons, verified fixes, and context
  loss as capture triggers while excluding routine progress and lookup-only saves.

## 2026-09-11

- **Use shared memory across projects in all four agents.** Codex, OpenCode,
  Agy and Claude Code can save and recall the same collection without
  per-project setup.
  [Use shared memory](docs/shared-memory.md).

- **Inspect everyday agent command flags offline.** `cairn agent search`,
  `remember`, `pull`, and `pull-evidence` now provide readable `--help` and `-h`
  output from the same flag definitions used for execution. Help needs no token,
  API, home directory, or stdin; malformed calls remain errors. Upgrade only the
  CLI.

## 2026-09-10

- **Inspect ordinary JSON requests from the CLI.** `cairn agent --help` and
  `cairn agent OPERATION --help` explain note corrections, citations, history,
  qualitative reviews and reconstruction with request examples. Help works
  without a token, API, home directory or stdin. Upgrade only the CLI.
  [Supported operations](docs/local-api.md#find-an-ordinary-request-format).

- **Expose the review tools in Codex configuration.** `codex-config` now includes
  `cairn_assessments` and `cairn_assess`. Existing allowlists need both names and
  a fresh session; upgrading the binary alone does not add them. Native Codex
  discovery and the review workflow passed.
  Correction and checks.

- **Review a task through native memory tools.** MCP and the OpenCode adapter
  add `cairn_assessments` and `cairn_assess` for owned assessment history and
  qualitative review writes. Reasons, earlier revisions and uncertainty remain;
  agent reviews remain testimony. Upgrade the tool executable/adapter and use
  the API binding repair; no migration is required.
  [Workflow and limits](docs/use-outcome-loop.md#native-review-tools).

- **Keep assessment writes and retries within the current profile.** The API
  now rejects an earlier receipt after its principal's repository or destination
  changes, including requests whose responses were already cached. Matching
  retries and earlier history remain intact. Update the API; no migration is
  required. Repair and compatibility.

- **Write a qualitative memory review.** The existing assessment guide now
  includes an authenticated write/read-back example with stable request retries
  and conflict handling. Unknown acceptance remains compatible with qualitative
  value. No upgrade is required. [Example](docs/use-outcome-loop.md#record-a-qualitative-review).

- **Keep observed expansion visible in use reports.** `expansion_observed`
  preserves the fact of a retained instrumented expansion alongside later
  testimony or citation. Existing usage labels, witnesses and unknown outcomes
  remain. Update the API or direct-store CLI; no migration is required.
  Meaning and checks.

- **Identify client setup and connection failures.** CLI and MCP now distinguish
  token-file I/O failure from an unavailable API connection, with actionable
  messages that omit private paths and credentials. Unknown errors remain
  masked. Upgrade the CLI/MCP executable; the current API and schema suffice.
  Behavior and verification.

- **Keep failed integration artifacts for diagnosis.** `make test-integration`
  stops its disposable PostgreSQL cluster and prints the retained directory when
  a check fails. Successful runs still remove their temporary files. This needs
  only the updated checkout, with no CLI/API installation.
  Checks and native investigation.

- **Reuse passage vectors after an idle worker exits.** The streaming API can
  retain a bounded snapshot in memory while releasing the loaded semantic model.
  A compatible fresh worker restores matching-model vectors; current eligibility
  and scores remain unchanged. Upgrade the API and prepared worker; no database
  migration or disk cache is added. [Behavior and limits](docs/semantic-discovery.md).

- **Refuse unusable harness settings before installation.** MCP startup and
  configuration generators enforce the existing scope byte limit. OpenCode
  setup now refuses malformed UTF-8 instead of silently replacing characters;
  configuration text and paths reject NUL. Valid Unicode remains unchanged.
  Repair and checks.
  Update the CLI; the existing API and database suffice.

- **Save guidance for one task or run.** Native MCP and OpenCode
  `cairn_remember` accept `scope: "task"` or `"run"`, using the host's search
  labels. Repository-wide capture remains the default. Update the MCP binary or
  bundled OpenCode adapter; the existing API/schema suffice.
  [Usage](docs/mcp.md#choose-capture-scope).

- **Continue a named task across OpenCode sessions.** `opencode-install --task`
  gives native searches a stable declared task while retaining native run IDs.
  Add `--run` to fix both labels, for example to match a compact launcher.
  Defaults remain session-derived. [Usage](docs/opencode-tools.md#continue-a-task-across-sessions).
  Update the CLI and bundled adapter; existing API and database versions suffice.

- **Reuse unchanged passages after note edits.** The optional semantic worker
  caches exact decoded passages within its existing lifetime. Localized edits
  only re-embed changed windows; current eligibility and cache limits remain.
  Measurements and limits.
  Update the prepared worker script and restart the API; no binary or schema
  upgrade is required.

- **Review one task across runs.** `use-report` and `run-report` accept exact
  `--task` and `--run` filters before pagination, including their authenticated
  JSON equivalents. [Usage](docs/use-outcome-loop.md#follow-one-task-across-runs).
  Existing report access and outcome interpretation remain; update the CLI/API,
  with no database migration.

- **Lower the room for one native search.** MCP and OpenCode `cairn_search`
  accept `available_tokens` beneath the configured host ceiling. Defaults and
  mandatory-context checks remain; changed room needs a new search request ID.
  [Usage and limits](docs/search-room.md). Update the CLI/MCP executable and
  native OpenCode adapter; no API upgrade is required.

- **Use structured pull arguments directly.** `agent pull` and `agent pull-evidence`
  now accept JSON on stdin when no trailing arguments are supplied. The shell
  forms, retry IDs and existing API expansion checks are preserved.
  [Usage](docs/index-and-pull.md); no API upgrade is required.

- **Integrate the preparatory Striatum path.** Native capture, observation, build
  inputs and supervisor correspondence are merged into Striatum main at
  `5848b23`, with historical-contract compatibility repairs. Native contracts
  remain disabled in the accepted catalog; this does not change the installed
  Cairn builds. Scope and checks.

- **Discover harness setup flags offline.** `mcp`, `opencode-config`, `codex-config`
  and `claude-config` now print useful `--help`/`-h` output and exit successfully
  (`af43ac7`).
  [Command help](docs/mcp.md#command-help) uses the registered flags and needs no
  credentials, running API or database.

- **Inspect a passage from a long earlier note.** [History excerpts](docs/record-history.md#read-a-passage-from-an-earlier-version)
  (`4999caa`) add optional byte ranges to exact-version reads through CLI/API, MCP and native
  OpenCode. Results retain full-source identity and lossless selected bytes;
  current access rules and per-call output budgets still apply.
- Documented [retiring obsolete advice](docs/ordinary-delete.md#retire-obsolete-advice-while-retaining-history)
  through existing guarded retraction. The guide distinguishes stopping future
  retrieval from hard deletion and explains the ordinary hosted-tool limitation.

- **Correct notes without rewriting unrelated instructions.** The existing edit
  tool supports [exact passage replacement](docs/local-api.md#replace-one-exact-passage)
  (`96e8eae`) and [verbatim append](docs/local-api.md#append-selected-guidance)
  (`664472c`). Both preserve other text, metadata, citations and earlier versions;
  stale edits refuse and identical retries retain their original results.
- **Find context by known code or error text.** Added
  [quoted search](docs/quoted-search.md) (`7dcf3dc`),
  [file and symbol associations](docs/entity-search.md) (`3ff1fcd`),
  optional [recent OpenCode file hints](docs/recent-file-hints.md) (`670cf19`), and
  [reviewed failure-signature retrieval](docs/failure-signature-search.md) (`61627b3`).
- **Supply context for an individual search.** Native tools can fill context
  fields the host left unset, without changing later calls or overriding host
  pins. [Per-call context](docs/search-context.md), `9f43b00`.
- **Inspect prior and competing guidance.** Added native
  [retained history](docs/record-history.md#native-tools) (`9b888e1`), explicit
  [qualified advisory conflicts](docs/advisory-conflicts.md) (`4df17af`), and
  authenticated [historical receipt reconstruction](docs/currentness-and-replay.md#recompile-a-retained-read-set)
  (`3f17cf2`). Historical content does not gain current authority.
- **Preserve reviewed lesson references.** Proposal conversions pin the linked
  lesson version, and retained review history survives later changes.
  [Proposal history](docs/demand-review.md#preserve-the-linked-lesson-version), `97816e9`.
- **Fix misleading or lossy behavior.** Refusal diagnostics retain known mandatory
  gates and distinguish category-budget refusal from selection (`c5fa55a`);
  native OpenCode arguments reject malformed Unicode before transport (`6c48411`).
  Refusal traces remain partial. [Diagnostics](docs/refusals.md),
  Unicode repair.
- **Reuse semantic workers across spaced searches.** Hosts can configure the idle
  lifetime of the optional local worker (`72e7c24`).
  [Semantic discovery](docs/semantic-discovery.md) retains labelled lexical fallback.

## 2026-09-09

- **Browse, refine and continue retrieval.** Added bounded browsing and continuation,
  kind filters, ranked-search continuation and optional local semantic discovery.
  [Index and pull](docs/index-and-pull.md), [semantic discovery](docs/semantic-discovery.md).
- **Read and maintain selected passages.** Added bounded note/evidence excerpts,
  preview source positions, authenticated retained history, and body-only edits
  that preserve metadata. [Record history](docs/record-history.md),
  [body revisions](docs/local-api.md#body-only-revisions).
- **Retain precise supporting sources.** Added binary evidence, selected-file
  capture, digest/passage citations and ordinary-note citations. JSON transport
  now accommodates the existing 64 KiB note and 1 MiB evidence limits even when
  escaping enlarges the request. Malformed Unicode requests refuse before decoding.
  [Evidence citations](docs/evidence-citations.md), [local API](docs/local-api.md).
- **Make harness setup repeatable.** Added the bundled OpenCode adapter installer,
  Codex and Claude configuration generators, and native OpenCode argument
  validation. [OpenCode](docs/opencode-tools.md), [Codex](docs/mcp.md#codex-example),
  [Claude Code](docs/mcp/claude-code.md).
- **Carry task intent into retrieval and execution.** Added phase/applicability
  capture, compact startup, saved task-file input, observed index execution and
  selected run-file fingerprints. Fixed missing-context precedence and refused
  oversized argv input before claiming a run.
  [Currentness](docs/currentness-and-replay.md), [compact startup](docs/compact-start.md),
  [observed indexes](docs/observed-index.md).
- **Inspect the running system and its records.** Added build identities,
  authenticated assessment history, use-history pagination, evidence impact,
  richer retirement previews and partial refusal traces.
  [Build identity](docs/build-identity.md), [use/outcome observations](docs/use-outcome-loop.md).

## 2026-09-08

- **Use ordinary memory through agent harnesses.** Added authenticated remember,
  search and paired pull commands; MCP search/pull/capture/edit; Codex conversation
  scope; native OpenCode session tools; and OpenCode configuration generation.
  [MCP](docs/mcp.md), [OpenCode tools](docs/opencode-tools.md).
- **Connect retrieval to observed work.** Added the authenticated runner, exact
  host-attempt binding, dynamic retrieval associations and retained-package
  execution with fresh eligibility checks.
  [Authenticated runner](docs/authenticated-runner.md),
  [use/outcome join](docs/use-outcome-loop.md).
- **Review repeated failures and govern changes.** Added failure proposal groups,
  record supersession, scope authorization, versioned policy changes and instruction
  category limits. [Demand review](docs/demand-review.md),
  [supersession](docs/supersession.md), [governed policy](docs/governed-policy.md).
- **Reconcile explicit restores.** Added guarded restore admission, withdrawal
  reapplication and forgotten-source dependency repairs.
  [Restore admission](docs/restore-admission.md).

## 2026-09-07

- Built the local note, context compilation and process-delivery loop (`e3b47c7`),
  then added the authenticated API, use/outcome join, currentness checks,
  historical recompilation and bounded index/pull.
- Added evidence-attached review, standalone failed-task proposals, conflict
  inspection, durable refusal records, ordinary deletion, audited forgetting and
  guarded lifecycle operations. Full history
  records the individual changes and verification limits.

## 2026-09-06

- Started the PostgreSQL record/version store and delegation-attribution
  reconciliation (`8cac00e`). This was the first source commit, before the later
  local-memory loop and harness interfaces.

## Upgrading an older alpha

Back up the dedicated store before applying forward migrations. Upgrade the CLI,
running API and applicable native adapter together before using new arguments.
Existing MCP processes retain their original executable until restarted.
Follow the [local-store instructions](README.md#get-started) and feature-specific
compatibility notes; replacing a binary is not a database rollback.

- Upgrade every database reader **before writing task-phase constraints**: old
  readers can ignore those constraints. [Phase compatibility](docs/currentness-and-replay.md#declared-task-phases).
- Upgrade writers and ordinary clients **before using file/symbol associations**:
  old writers can drop metadata they do not understand. Associations use migration
  034. [Association compatibility](docs/entity-search.md).
- Review the migration and reader requirements for
  [citation metadata](docs/evidence-citations.md) and
  [failure-signature sharing](docs/failure-signature-search.md) when upgrading
  across those additions. Earlier receipts keep their historical representations.

The task-value inventory
separates useful observations, failed trials and unknown net benefits. This
changelog describes implemented capabilities; the [roadmap](docs/roadmap.md)
retains the unfinished requirements.
