# Swarm view as a factory control room

Status: **version 1, 2026-11-29, for review.** Work: CAIRN-826. Campaign:
`swarm-factory-ui`. This is a design. It builds nothing and changes no
running system. Its evidence is the campaign's research digest (Cairn record
`bdc434c6-a040-4443-a5d8-df7e1be44d8a`, version 12) and the lead's own looks
at the live page; where a number comes from the digest the text says so.

The owner runs 50 to 100 coding agents and has opened the swarm view twice.
The verdicts, word for word: "wow, that swarm view is shit." and "the UI is
not great and should reflect a good software factory UI." This document says
what the page becomes: the control room of a software factory. The
[prototype](swarm-factory-ui-prototype/index.html) shows it with invented
data. When the two disagree, the prototype shows the intent and this document
is corrected.

The boundary of
[decision 0022](../decisions/0022-kernel-boundary-and-swarm-view.md) holds:
Herdr manages sessions, Plane tracks work, Cairn stores and delivers and does
not act. No agent's prompt grows because the page exists. Where this design
asks for more than the boundary gives, the text says "owner decision" and
[section 9](#9-decisions-for-the-owner) lists it.

## 1. Principles and the factory model

### What the owner asks

The page answers six questions:

1. What can I advance? (what needs the owner)
2. Who works on what?
3. Who waits on whom?
4. Who is low on context room?
5. What landed?
6. What does it cost, and what capacity is left?

The owner reads on a desktop and on a phone, writes short prompts, and follows
links. A row never asks the owner to copy a command.

### What is wrong today

Measured on the live page on 2026-11-29, as its user. Counts and sizes only.

- The landing page is 3,601 px tall at 1280 px and 7,229 px at 390 px. A
  campaign page with seven members is 3,167 px and 8,203 px.
- The five figures at the top count only the sessions outside campaigns. The
  members of a campaign are inside "2 active campaigns". No figure gives the
  total of the plant.
- A campaign page shows one member on its first screen.
- Nothing says what landed. Nothing says what it costs. Quota is not on the
  page.
- A row can still ask the owner to copy a command (the focus command of a
  pane).
- The header of a campaign page shows four ages for four sources, whether
  or not one of them is old. The landing page shows none.

From the research digest, measured the same day:

- 67 rows need the owner. None is younger than 24 hours: 7 are one to seven
  days old and 60 are older. 52 print a command. No row is a live question,
  decision or turn.
- 63 sessions are online. 37 of them are helper conversations of Antigravity
  that have ended (CAIRN-906), so the plant looks larger than it is.
- 15 of 63 sessions report what they work on.
- No registered wait exists in the store. "Who waits on whom" is empty text
  on every row, while four research strands wait on their lead in plain
  sight of the message log.
- One open landing page reads the store 12 times in 65 seconds, with a
  median of 764 ms for each answer.

### Principles

1. **The plant comes first.** The first screen counts every online session,
   in a campaign or not. A campaign is one line of the plant, not a separate
   page with its own totals.
2. **Quiet when normal.** The page is grey and black. Colour means that
   something is abnormal: amber for "needs you", red for "stopped". A plant
   with no trouble shows no colour. Each state also has its own shape, so
   that colour is never the only sign.
3. **Trouble sorts to the top.** Every list puts what waits on the owner or
   is stuck first, then what works, then what is idle. Idle and old things
   are counted and folded.
4. **One row, one line, one action.** A row says what, where, since when and
   how many agents wait behind it. Its action is a link or a button with a
   verb on it.
5. **Every call can be answered.** A row is in "Needs you" only when the
   owner can do something about it. A log entry or an agent's own note is
   never a call on the owner.
6. **The page says what it does not know.** A value that is old, missing or
   unreadable is drawn as such, with its age or its reason. It is never
   drawn as zero or as "fine".
7. **Dense, and the same on a phone.** Each agent is one small mark, so the
   first screen at 1280 px holds the totals, the calls on the owner and the
   lines with trouble for a plant of one hundred agents. At 390 px the same
   parts stack in the same order.
8. **Read first.** The page reads the store and the host. It writes only
   when the owner uses an action, and each action is an operation that Cairn
   already has.

### The factory model

Each factory term names an object that exists today.

| Factory term | Real object | Where it lives |
| --- | --- | --- |
| Plant | The collection: every online session of every project on the host. | `agent_session` rows that are online. |
| Line | A group of agents with one purpose. A campaign is a line. The sessions in no campaign form one line for each project that they report. | `agent_team_campaign` and its members; else the session's `project`. |
| Station | One agent session: `agent-N`, its harness and model, its pane. | `agent_session`; the Herdr pane, read live. |
| State of a station | Needs you, stalled, working, finished, idle. Offline stations are counted, not drawn. | See [the rule](#state-of-a-station). |
| Work in progress | What a station holds now: a leased request, an open assignment, the task that it reported. | Leased `agent_delivery` rows; open `campaign_ledger_item` rows of kind assignment; task text or prompt line. |
| Flow of a line | Its assignments by status: planned, dispatched, in progress, review, completed. | `campaign_ledger_item` of kind assignment. A project line has none. |
| Queue | Work that waits for a station: pending deliveries, and the age of the oldest. | Pending `agent_delivery` rows. |
| Who waits on whom | A request that its recipient has not answered: the sender waits on the recipient. A registered wait counts too, when one exists; today the store holds none. | Deliveries of kind request that are pending, leased or held and not replied; `agent_wait` and its dependency event. |
| Quality gate | A point where work stops until someone decides: an open decision, a blocker, a hold, a checkpoint, a handoff that is due. | `campaign_ledger_item` of kind decision, blocker and hold; `agent_overdue_checkpoint` and `expect_by` of a request; the handoff check. |
| Andon | A call for help, in two steps as on a factory line: a call (amber) asks for the owner while work goes on; a stop (red) means that something no longer moves. The list "Needs you" is the andon board. | The twelve row types of "What needs the owner" in [swarm view](../swarm-view.md). |
| Capacity | What is left to work with: the quota of each subscription, the tokens used in a day, the context room of each station, the idle stations. | Quota and tokens: a new read. Context room: the transcript reader. Idle: the state of a station. |
| Shift log | What happened in the shift: what landed, what was completed, decided, answered, started and stopped. | `agent_event` envelopes; ledger items that reached completed or settled; sessions that started or stopped; landings on trunk, told to Cairn as notices (owner decision 2). |
| Shift | A window of time on the log: the last 8 hours, 24 hours or 7 days. | A choice on the page. Nothing is stored. |

The page speaks to the owner in plain words: "Needs you", not "andon";
"agent", not "station". The factory terms name the parts in this document
and three of them are on the page: plant, line and shift log.

### State of a station

One state for each online session. The first rule that holds gives the state.

| State | Rule | Mark |
| --- | --- | --- |
| Needs you | Herdr reports the pane as `blocked`, or the host reports `owner_turn_required` for the session. | Amber diamond. |
| Stalled | The session meets `pending_starved` or `hold_stalled`, the checks that Cairn already has. | Red square with a cross. |
| Working | Herdr reports the pane as `working`. With no pane on this host: the session reported itself busy. | Solid dark square. |
| Finished | Herdr reports the pane as `done`: the agent ended its turn and its output has not been looked at. | Hollow square with a dot. |
| Idle | Every other online session. | Hollow square. |

A session that is stopped or offline has no mark. Its line counts it ("+2
offline") and the line screen lists it in a fold.

A helper conversation that has ended is not a station. Today Cairn keeps
such a conversation online while its client lives (CAIRN-906). The page does
not hide sessions by a guess of its own: the count is right when CAIRN-906
is done, and slice 1 depends on it.

## 2. Screens

Six screens, one address each. Every screen has the same top strip.

| Screen | Address | Question it answers |
| --- | --- | --- |
| Plant | `/` | What is the plant doing? Where is it stuck? |
| Needs you | `/needs` | What can I advance? |
| Line | `/line/NAME` | Who works on what in this line? Who waits on whom? |
| Station | `/agent/agent-N` | What is this agent doing, holding and waiting for? |
| Capacity | `/capacity` | What does it cost? What is left? Who is low on context room? |
| Shift log | `/log` | What landed? What happened? |

An address holds a screen name, a line name or an agent label, and nothing
else. The present addresses (`/?campaign=NAME`) lead to the line screen.

### Top strip

One line, fixed to the top of every screen.

- At 1280 px: the word "Plant"; the four screens Plant, Needs you (with its
  count), Capacity and Shift log; one mark for freshness on the right.
- At 390 px: the word "Plant" and the freshness mark. The four screens are a
  bar at the bottom of the screen, where a thumb reaches them. Each target is
  at least 44 px high.
- The freshness mark reads "Live, read 2 s ago" in grey. It turns amber and
  changes its words when a source is old or failed ([section 4](#4-states)).
  One mark replaces the four ages of today's header. A click on it lists
  every source with its own age: the store, pane state, context room, quota
  and tokens. The mark is not a live region: a screen reader hears it when
  its state changes, not on every tick.

### Plant

First screen at 1280 by 800 px, top to bottom:

1. **The plant now**, one band of about 110 px. On the left: the number of
   agents online and of lines; one bar that splits the agents by state, with
   the five numbers below it. On the right, three figures, each a link to its
   screen:
   - "Needs you": the number of rows, the age of the oldest, and the number
     of agents that wait behind the rows.
   - "Capacity": the smallest share of quota that is left and its
     subscription; the number of agents low on context room and the number
     whose fill is not known.
   - "Landed this shift": the number of landings, completed assignments and
     replies in the last 8 hours.
2. **Needs you**, at most four rows of about 44 px, in the order of the
   screen "Needs you". Each row: type, title, line and agent, age, number
   waiting, one action. Rows of one "look at" type that no agent waits
   behind share one row ("6 stopped agents left work in their inbox", with
   the age of the oldest), so that one old cause cannot fill the four places.
   A link leads to the full list. With no row this is one grey line:
   "Nothing needs you."
3. **Lines**, one row of 36 px for each line, trouble first. Each row: the
   name; one mark for each agent, by state; "4 of 9 working" and, in colour,
   the agents that need the owner or are stalled; the queue (items that
   wait, and the age of the oldest); the agent with the least context room;
   the time of the last entry in the log. A mark leads to its agent, the
   name to the line.
4. **Idle lines**, one block below the rows. A line is idle when every agent
   in it is idle, none is at 90% of its context window, nothing waits in a
   queue and no row needs the owner; a campaign with no agent online is idle
   too. With three or more such lines they are drawn together, each as its
   name, its marks and its number, side by side. The marks stay, so idle
   capacity can still be seen. The live plant has a long tail of projects
   with one idle agent; this block is where they go.

Below the first screen: the newest seven entries of the shift log, and the
longest waits of the plant as pairs ("agent-4102 → agent-4107, for the
latency figures, 1 h 04").

First screen at 390 by 844 px: the top strip; the bar of states with its
numbers on two lines; the three figures side by side; two rows of "Needs
you", each of three lines, with a link to all; then the first three lines,
each as a block: name and last time, the marks, the counts. The bar of
screens is at the bottom. Marks are not links at this width; the name is.

With 100 agents in 13 lines the screen is 1,336 px tall at 1280 px and
2,302 px at 390 px in the prototype. On a phone the log and the waits show
three entries each, with a link to the rest.

Checked against the live plant. On 2026-11-29 at 17:45 PST the lead fed the
prototype with the live reads, privately and for a look only (63 agents in
15 lines, 7 rows that need the owner). Plant was 1,033 px tall at 1280 px
and 2,504 px at 390 px, against 3,601 px and 7,229 px for today's landing
page at the same hour. All 15 lines were on the first screen at 1280 px.
That look found the two rules above that the invented data had not shown:
the idle lines, and the shared row for alike rows.

### Needs you

First screen at 1280 px: a headline ("10 rows need you") with the number of
agents that wait behind them. Then the rows in three groups, named by what
the owner does:

- **Answer**: a question on the board, a request or a reply sent to the
  owner, a decision, a workstream decision.
- **Unblock**: an agent that waits for the owner's turn in its pane, an
  escalation.
- **Look at**: a stalled agent, failed deliveries, a wait that timed out, a
  missed checkpoint, work in the inbox of a stopped agent, a handoff that is
  due.

Current and standing rows. A row is **current** when it opened in the last
24 hours, or when an online agent waits behind it. Every other row is
**standing**: it is in one fold at the end, grey, and not in any count. A
row about a stopped agent that nobody waits behind is standing from the
start. Today the page draws the line at 7 days, and on the live store every
one of its 67 rows is older than a day. Alarm practice in control rooms asks
for fewer than five alarms that stand for more than a day; the fold is where
such rows go until the owner clears them (owner decision 4).

With more than ten current rows, the rows of one "look at" type that nobody
waits behind are one row with their number, which unfolds.

The order of rows, here and on Plant: most agents waiting first; then
"Answer" before "Unblock" before "Look at"; then the newest. A new call with
nobody waiting is more likely to be true still than one that is six days
old. A row is one line: type, title, line and agent, age, number waiting.

The type of a row is one or two words: Question, Sent to you, Decision,
Your turn, Escalation, Stalled, Failed, Timed out, Checkpoint, Stopped,
Handoff due. It is amber, or red when something stopped: Stalled, Failed,
Timed out, Stopped.

Choosing a row shows its detail beside the list: the title in full, one or
two sentences of what happened, the agents that wait behind it by label, the
main action as a button and one second action. At 390 px the detail is a
sheet that rises from the bottom.

A title is a sentence that a person can read without opening the row. A row
about an event with no summary is titled by its sender and kind ("Reply from
agent-4131"), never by a UUID (CAIRN-894).

### Line

First screen at 1280 px:

1. The header: a way back to the plant; the name; "campaign" or "project, no
   campaign"; agents online and offline; the root and the age of the line;
   the purpose in one line (the campaign's description, which unfolds).
2. For a campaign, two parts side by side. **Flow of the line**: five boxes
   in a row with the number of assignments that are planned, dispatched, in
   progress, in review and completed. **Gates**: each open decision, blocker,
   hold and checkpoint with its age or its due time; a gate that waits for
   the owner says so in amber.
3. **Agents**, one row of about 53 px each, trouble first: state and time in
   that state; label and role; what it works on, with the source of that
   text below it; what it holds and what waits for it; whom it waits on;
   context room as a bar and a number, with the compactions. "Waits on" is
   an open request that the other agent has not answered; a request to
   several agents says how many have answered ("2 of 3 replies are in").
   Eight agents
   are on the first screen and twelve by 1,100 px. Agents that are not online
   are one folded line.

Below: the messages of the line, newest first, in a pane that scrolls by
itself; and who waits on whom, as pairs.

A project line has no campaign record. Its screen has the header, the
agents, the messages and the waits. In place of flow and gates it says once
that Cairn has no assignments, gates or roles for these agents.

At 390 px the flow is five narrow boxes, the gates stack below it, and each
agent is a block of up to four lines.

### Station

One screen for one agent, in a campaign or not. First screen at 1280 px, two
columns.

- Left: **Works on**, the text in large type with its source named; the
  tracker item as a link. **Holds**: the requests that it has leased, with
  their age. **Queue**: what waits for it and for how long. **Waits**: whom
  it waits on, and who waits on it. **Messages**: the newest ones that it
  sent or received.
- Right: **Context room**: the fill as a number and a bar with a mark at 90%;
  tokens used and window; compactions; when it was measured. **Agent**: line,
  role, harness and model, subscription, pane, time online. The pane is
  named as Herdr names it for a person: the number of the workspace and the
  tab ("Herdr #12 · tab 4"), not the pane ID. Then the actions: "Write to
  agent-N", and "Show in Herdr" (owner decision 5).

"Works on" takes the first of these that exists, and always says which:
the open assignment that the agent owns in the ledger of its line; the task
text that the agent reported; the first line of the newest prompt that the
owner typed (CAIRN-892, with CAIRN-905 for conversations that an agent
started, and CAIRN-907 for two more harnesses); the request that it holds;
the newest message that it sent.
With none: "Nothing reported", and why. The generated ledger counts are not
task text (CAIRN-869).

At 390 px the two columns stack, the left one first.

### Capacity

First screen at 1280 px, four bands.

1. **Quota of each subscription.** One row for each subscription: its name,
   harness and the agents online that use it; one bar for each window. The
   dark part of a bar is what is used. A tick marks the share of the window
   that has passed, so a bar past its tick is used faster than the time
   goes. Beside the bar: "62% left, resets in 3 d 4 h". Under 15% left the
   bar and the number are amber. A window that the usage service could not
   name says so. A subscription whose reading is old shows no bar, the last
   reading in words and its age. The band says once: cost is quota used;
   Cairn knows no prices.
2. **Tokens in the last 24 hours**, one bar for each harness and the total,
   from the token service of the host. A link opens the usage page of the
   host for the detail. The page links to that page; it does not rebuild it.
3. **Context room.** Every agent is one mark, placed by the share of its
   window that is used, in steps of 5%. The part from 90% is shaded. Below:
   one row for each agent at 90% or more, with its line, compactions and
   state. A fill is an alarm only when it was measured in the last 24 hours.
   An agent that has been idle for days keeps its old figure in grey with
   its age and raises no colour; on the live store 46 of 60 measurements
   are older than a day (digest). Agents whose fill cannot be measured are
   counted with the reason, and the page says that they are not counted as
   fine (CAIRN-866).
4. **Hands.** One row for each harness and model: agents working, needing
   the owner, stalled, finished and idle. The headline is the number of idle
   agents.

At 390 px each subscription is a block, and the three bands stack.

### Shift log

First screen at 1280 px: the choice of shift (8 hours, 24 hours, 7 days); one
line of counts (landed on trunk, assignments completed, replies, started,
stopped); a filter by type; then the entries, newest first, one line each:
time, type, line, agent, what happened, and the tracker item as a link.

Types of entry: landed; completed; decided; reply; started; stopped;
handoff; compaction; an action of the owner. A landing is marked so that it stands
out from the rest.

## 3. Element trace

### Reads

Existing reads, as [swarm view](../swarm-view.md) describes them:

| Read | Route | Holds |
| --- | --- | --- |
| E1 landing | `GET /api/swarm/landing` | `campaigns` (with `active_members`, `online_members`), `agents` (sessions in no campaign, with `session`), `flow` (`deliveries`, `waits`, `by_member`), `context_room`, `last_sent`, `events`, `needs_you`. |
| E2 campaign | `GET /api/swarm/campaign`, and `snapshot` on the stream | `campaign`, `members` (with `role_label`, `session`, `holds`, `plane_issues`), `lineage`, `handoff`, `ledger`, `flow`, `needs_you`, `context_room`. |
| E3 host | `GET /api/swarm/panes`, and `herdr` and `window` on the stream | `herdr.panes` by agent (`agent_status`, `pane_id`, `tab_id`, `workspace_id`); `window.windows` by agent (`used_tokens`, `window_tokens`, `model`, `measured_at`, `compactions`); `window.unknown` by agent with the reason. |
| E4 event | `GET /api/swarm/event` | One event, its deliveries and its body, when the owner opens it. |
| E5 log | `log` on the stream | The event envelopes of one campaign. |
| E6 prompt line | CAIRN-892, landing on 2026-11-29 | The first line of the newest typed prompt of a session. |

New reads. None needs a new table, and none stores what it reads.

| Read | What it is | Why |
| --- | --- | --- |
| N1 plant | One read for the first screen, over every online session: for each session its line (campaign or project), the facts of its state, its queue counts and its waits; for each line its counts; the totals. Built from the queries of E1 and E2. Also sent on a stream (`GET /api/swarm/stream` with no campaign) when it changes. | Today the landing read leaves out campaign members, and it costs about one second (CAIRN-874). |
| N2 needs | The rows of "Needs you" for the whole plant in one list, each with its line: the rows of E1 and of every active campaign's E2. | Today the rows are split over the landing page and each campaign page. |
| N3 agent | The detail of one session by label, in a campaign or not: session, holds, flow, context room, its newest messages. | Today the detail is inside E1 or E2, by where the session belongs. |
| N4 shift | Entries since a time, newest first, at most 500: event envelopes of the collection; ledger items whose status became completed; sessions that started or stopped; coordinator handoffs; compactions. All from rows that exist. | "What landed" has no read today. |
| N5 quota and tokens | Two services of the host, read on loopback on one loop with its own age. The usage service (`agent-usage-quota-observations/1`): for each account its windows with `remaining_percent`, `resets_at`, `duration_seconds`, `freshness`, and whether the window could be named. The token service (`token-dashboard.daily-burn.v1`): tokens of the last 24 hours by lane. | Capacity and cost. **Owner decision 1.** |
| N6 landings | One notice for each landing on trunk, published to a Cairn topic by the landing tool (`git-land`) when it succeeds: project, short hash, first line, agent. The topic wakes nobody, so no prompt grows. The page reads the notices through N4 like any other event. The other way, reading local git from the server, is not recommended. | "What landed" in the plain sense, also for the agents in no campaign, which write no ledger. **Owner decision 2.** |
| N7 subscription of a session | The binding of each session (`agent_session.binding`, in the store today) and a map from binding to the account name of the usage service. The map is a file that the server reads at start; it holds names, no credentials. A binding with no entry is counted under "subscription not known". | To say which agents a low quota will stop. Built with N5. |
| N8 names of panes | The number and label of the Herdr workspace and tab of a pane, read with the pane state (an addition to E3). | So that a pane is named as the owner sees it in Herdr. |

### Elements

| Screen | Element | Source |
| --- | --- | --- |
| Top strip | Count on "Needs you" | N2, current rows. |
| Top strip | Freshness mark | `tick.db_observed_at`; `observed_at` and `status` of E3; the age of N5. |
| Plant | Agents online, lines | N1. |
| Plant | Bar and numbers by state | N1 with E3 `herdr.panes[].agent_status`; the rule in section 1. |
| Plant | Figure "Needs you": rows, oldest, agents waiting | N2: `since`, `waiters`. |
| Plant | Figure "Capacity": least quota left | N5. |
| Plant | Figure "Capacity": agents low on context room, not known | E3 `window.windows[].near_limit`, `window.unknown`. |
| Plant | Figure "Landed this shift" | N4 (completed, replies) and N6 (landings). |
| Plant | Four rows of "Needs you" | N2: `type`, `title`, `since`, `waiters`, `refs`, `action`. |
| Plant | Line row: name, kind | N1: campaign name, or project. |
| Plant | Line row: marks | N1 and E3, one for each online session. |
| Plant | Line row: offline count | N1: members that are not online (`active_members` less `online_members` in E1 today). |
| Plant | Line row: queue | `flow.by_member[].pending`, `oldest_pending`, summed for the line. |
| Plant | Line row: least context room | E3 `window.windows`, greatest fill in the line. |
| Plant | Line row: last | N4, newest entry of the line. |
| Plant | Longest waits | `flow.deliveries` of kind request, not replied: sender, recipient, summary, age; and `flow.waits` when a wait is registered. |
| Needs you | Rows, groups, counts | N2. The group is a fixed map from the row type. |
| Needs you | Standing rows | N2, counted by type. |
| Needs you | Detail of a row | N2 `detail`, `refs`; E4 when the owner opens the event. |
| Line | Name, purpose, root, age | E2 `campaign` (`description`, `root_agent`, `created_at`). |
| Line | Flow of the line | E2 `ledger` where `kind` is assignment, counted by `status`. |
| Line | Gates | E2 `ledger` of kind decision, blocker, hold where `open`; `handoff`; requests with `expect_by`; `needs_you` rows of type missed checkpoint. |
| Line | Agent row: state | E2 `members[].session` with E3; the rule in section 1. |
| Line | Agent row: label, role | `members[].label`, `role_label`. |
| Line | Agent row: works on | `ledger` assignment that the agent owns; `session.task_summary`; E6; leased delivery in `flow`; `last_sent`. |
| Line | Agent row: holds and queue | `members[].holds`; `flow.by_member[]` (`leased`, `held`, `pending`, `oldest_pending`). |
| Line | Agent row: waits on | Open requests that the agent sent (`flow.deliveries`, with the number replied for a group); `flow.by_member[].waits_on`. |
| Line | Agent row: context room | E3 `window.windows[]`; `context_room.by_agent[].compactions`. |
| Line | Messages | E5, or `events` of E1 for a project line. |
| Line | Who waits on whom | As "Longest waits", for the line. |
| Line (project) | Agents, messages | E1 `agents`, `flow`, `events`, by `session.project`. |
| Station | All parts | N3; pane from E3 `herdr.panes[]` and N8. |
| Station | Tracker link | `plane_issues`, with `--plane-url`. |
| Station | Subscription | N7. |
| Capacity | Quota rows | N5; agents online for each: N7. |
| Capacity | Tokens in the last 24 hours | N5, the token service. |
| Capacity | Tick for time passed | N5: `resets_at` and `duration_seconds`. |
| Capacity | Context room marks, rows, not known | E3 `window`; `measured_at` decides whether a fill is an alarm. |
| Capacity | Hands | N1 by `session.harness` and `observed_model`. |
| Shift log | Entries and counts | N4, which holds the landing notices of N6. |
| Shift log | Tracker link | Identifier text in the summary, with `--plane-url`. |

## 4. States

The prototype has a switch for these six states.

| State | When | What the page shows |
| --- | --- | --- |
| Normal | All sources answer. | As in section 2. The freshness mark is grey: "Live, read 2 s ago". |
| Empty | Agents are online and nothing needs the owner, nothing was said, nothing landed. | Each part says so in one grey line, in words that tell what would appear: "Nothing needs you." "Nothing happened in the last 8 hours." "No agent waits on another." No picture, no large empty box. Lines still show their idle agents. |
| Stale | The stream is lost, or the store read fails for more than 10 seconds. | The mark is amber: "Not live, last read 14:26". A band under the strip says when the page lost Cairn and that everything below is as it was then. All text turns grey. Every action is off and says why. The page tries again by itself and returns to normal without a reload. |
| Degraded | One source fails while the store answers: Herdr, the transcript reader, or quota. | The mark is amber: "Live in part, 2 sources failed". A quiet band names each failed source and since when, and says what is still live. Only the parts that need the failed source change, as the next table says. |
| 100 agents | 100 online sessions in 13 lines. | The same screens. Lines with trouble are on the first screen; the plant is 1,320 px tall at 1280 px. A line with more marks than fit one row wraps them to a second row. |
| No agents | No session is online. | The bar is an empty outline and the band says "No agent is online" and when the last one stopped. "Needs you", the lines with their offline counts, the quota and the shift log stay. |

What a failed source changes:

| Failed source | Change |
| --- | --- |
| Herdr (pane state) | An agent is "busy" or "idle" as it reported itself; the words say "busy", not "working". "Needs you" and "finished" cannot be told from idle: the bar has three parts, and the plant says so in one sentence. The screen "Needs you" says that rows of the type "Your turn" are missing. The pane of an agent reads "not readable". |
| Transcript reader | Context room reads "not known" with the reason. Unknown agents are counted in the figure "Capacity" and on the screen, never as fine. |
| Quota (N5) | The figure "Capacity" shows "?" and "quota not readable". Each bar is an empty pattern. The band says since when and that it shows nothing rather than an old figure. |
| One reader for one agent | That agent only: "not known", with the reason. |
| A source of "Needs you" | The rows of the other sources stay; one line names the source that could not be read (as today). |

Rules for attention:

- Two signal colours and no more. Amber is a call: the owner can advance
  something, or a quota is under 15%. Red is a stop: something no longer
  moves, or a context window is at 90% or more by a measurement of the last
  24 hours. Nothing that is normal has a colour; "working" is black, not
  green.
- A measured share is a bar with a mark at its limit, not a bare number.
- No sound, no blinking, no notification from this page. The board calls the
  owner; the page is where the owner looks.
- A row leaves "Needs you" when its cause is gone. The owner never has to
  dismiss a row to make the count right.
- Standing rows are folded and not counted, so that the count means "now"
  (the rule is in section 2, "Needs you").
- An old value is never shown as current. It carries its age, or it is
  replaced by "not known".
- A number that is zero and a number that is not known look different: "0"
  and "?".
- A failed source never takes the store's parts with it: with Herdr, the
  transcript reader or quota down, every row and action that needs only the
  store still works.
- Text has a contrast of at least 4.5 to 1, and the outline of a mark, a bar
  or a control at least 3 to 1, in the light and in the dark theme.

## 5. Operator actions

Every action is a button or a link. None shows a command.

Inside Cairn's boundary today:

| Action | Where | Operation |
| --- | --- | --- |
| Open an agent, a line, a row | Everywhere | Navigation. |
| Open the tracker item | Station, shift log, gates | A link, when the server has `--plane-url`. |
| Read a message | Needs you, messages | `GET /api/swarm/event`. The body is read only then. |
| Read and acknowledge | Needs you, rows "Sent to you" | `action/acknowledge`. |
| Write to an agent | Station; Needs you (decision, stalled, handoff) | `action/send`: a request or a notice, delivered at the agent's next turn. The page shows it as sent and not yet seen until the agent takes it. |
| Replace my earlier notice | Station, in the form "Write" | `action/send` with `supersedes`. |
| Cancel one delivery | Station, queue | `action/cancel-preview`, then `action/cancel-delivery`. The preview stays as today. |
| Cancel a wait | Station, waits | `action/cancel-wait`. |
| Answer on the board | Needs you, rows "Question" | A link to the board when the server is started with its address (a new flag `--board-url`, like `--plane-url`). Without it the row says "Answer on the board at home". |

Wider than today. Each is an owner decision in section 9:

- **Write to, and cancel for, an agent in no campaign** (CAIRN-902). Today a
  send and a cancellation need a campaign, and 57 of 63 online sessions are
  in none (digest). These are the same operations on the same delivery path,
  with a wider rule for who may be addressed.
- **Reply to a request** from the page, as a response that names the request
  as its cause (CAIRN-867, open).
- **Acknowledge the old deliveries to the owner at once** (CAIRN-873, open).
  Today the owner's inbox is acknowledged one by one in order.
- **Show in Herdr.** One click brings the agent's pane to the front in Herdr.
  The page would call `herdr agent focus` and nothing else: no keys, no
  prompt, no start or stop. Decision 0022 says today that the view does not
  focus a session, so this changes the boundary by one sentence.

Not offered, and why: starting, stopping or compacting an agent (Herdr and the
harness do that); moving a tracker item (Plane does that); answering a board
question on the page (the board has its own rules for lifetime and default);
any action on more than one delivery at once (each delivery has its own
recovery).

## 6. Privacy, performance, deletions

### Text on the page

| Text | Where it may be shown | Rule |
| --- | --- | --- |
| Labels and names: `agent-N`, line, role label, harness, model, subscription, pane ID | Every screen | They also may be in an address. |
| One-line texts that an agent wrote: event summary, ledger summary, task text, campaign description, first line of a commit | Every screen, one line, cut at 120 characters on Plant and at the width of the row elsewhere | The full text on Station and in a detail. |
| First line of a prompt that the owner typed | Line and Station, as "works on", marked "first line of your prompt" | Approved by the owner on 2026-11-29 for this purpose. Not on Plant, not in the log, never more than the first line. |
| Body of a message | Only after the owner opens the message | Read then, at most 16 KiB, not kept by the page. |
| Terminal title of a pane | Station only | It can hold a path or a host name. |
| Transcript text, tool output, tokens, token-bearing addresses, the text of a board card | Nowhere | The readers take counts, times and names only, as today. |

Rules for the page itself:

- Text from the store is put on the page as text, never as markup. The only
  links made from text are tracker identifiers.
- An address, the page title and the browser's storage hold no text from the
  store. Storage holds choices of the owner only: the shift, an open fold.
- The page loads nothing from another host: no font, script, style or image.
  The server sends `Content-Security-Policy: default-src 'self'`,
  `Referrer-Policy: no-referrer` and `Cache-Control: no-store`.
- The doors do not change: loopback with the token, and the tailnet address
  for the owner's login and devices.
- A screenshot of the live page holds private text. It is never committed and
  never published. Tests and the prototype use invented data.

### Performance budget

| Measure | Today | Budget |
| --- | --- | --- |
| Plant read (N1), server time, on the live store | Median 764 ms for the landing read (digest, 12 reads); 1.17 s in the lead's one read | 250 ms at the 95th percentile with 100 online sessions and the live backlog. The digest measured the two slow queries at 1,002 ms and at 40 ms after one change (CAIRN-874). |
| Line read (E2) | 80 to 180 ms | 150 ms at the 95th percentile. |
| Database time of one open page | 19 CPU-seconds of the database in 65 s, and 2.55 MB sent (digest) | Under 5% of one backend, averaged over a minute. No read while no browser is connected. Two tabs share one read loop. |
| Time until a change is on the page | 2 s (campaign stream), 5 s (landing) | 5 s for the store, 10 s for pane state, 5 minutes for quota. |
| Plant snapshot | Not measured | At most 60 KB for 100 agents before compression. Sent only when it changed. |
| First screen complete | Not measured | 1 s on loopback, 2.5 s on a phone over the tailnet. |
| Height of Plant with 100 agents | 3,601 px at 1280 px with 63 sessions online, 56 of them on that page | 2,000 px at 1280 px and 2,500 px at 390 px: two and a half and three screens. The prototype has 1,336 px and 2,302 px. |
| Height of Line with 12 agents | 3,167 px with 7 members | 1,400 px at 1280 px. |
| Elements on Plant with 100 agents | Not measured | 1,500. The prototype has 577. |
| Scripts and styles | 3,160 lines | 150 KB, no framework, no build step, no web font. |
| Redraw | An unchanged answer is not drawn again | The same, by row: a fold, a chosen row and the scroll position stay through an update. |

### What to delete from the present page

1. The five figures that count only the sessions outside campaigns.
2. The landing page and the campaign page as two pages with two sets of
   rules. Members of a campaign are part of the plant.
3. The copy control and the fold for the focus command of a pane, and the
   fold with the command line that resolves a row.
4. The four ages in the header of a campaign page.
5. The paragraph that explains the near-limit rule above every roster. One
   sentence on Capacity replaces it.
6. A full row for each member that is not online (CAIRN-893).
7. Titles made of a kind and a UUID (CAIRN-894).
8. The generated ledger counts under "Working on" (CAIRN-869).
9. The cell "Cairn-injected since compaction" in the roster. It stays on
   Station as one line, for an agent whose fill is not known.
10. The words "online, idle" as a state beside a separate pane tag. One state
    replaces both.

## 7. Acceptance criteria

Each criterion has a number that does not change. Each is checked by a browser test on a seeded store, or by a server
test. "The seed" is a fixture with 100 online sessions in 13 lines, three of
them campaigns, with the rows and states of the prototype.

Plant

- **AC-01** With the seed at 1280 by 800 px, without scrolling, the page shows: the
   number of agents online; five numbers by state whose sum is that number;
   the count of "Needs you"; four rows of "Needs you"; at least eight lines.
- **AC-02** The sum of the marks of all lines equals the number of agents online, and
   a member of a campaign is counted once.
- **AC-03** At 390 by 844 px, without scrolling, the page shows the bar of states,
   the three figures, two rows of "Needs you" and at least two lines; the
   page does not scroll sideways at any screen.
- **AC-04** With the seed the page is at most 2,000 px tall at 1280 px and 2,500 px at
   390 px, and the first row of "Needs you" starts above 600 px at 1280 px.
- **AC-05** Lines are in this order: lines with an agent that needs the owner or is
   stalled, or with a row in "Needs you"; then by agents working; then by
   size.
- **AC-34** With five lines in the seed whose agents are all idle, those lines take
   no row each: they are in one block "Idle lines", and each still shows one
   mark for each agent.
- **AC-35** With six rows of the type "Stopped" that no agent waits behind, Plant
   shows them as one row with the number six, and the screen "Needs you"
   lists all six.
- **AC-36** A row with two agents waiting is above a row with one; with equal
   numbers, a question is above a stalled agent; with equal numbers and
   group, the newer row is first.
- **AC-06** Each state has a mark of its own shape. A test reads the state of a mark
   from its accessible name, not from its colour.

Needs you

- **AC-07** No row on any screen contains a command line, and no control copies one.
   A test fails when the text of the page matches a shell command of the
   present page (`herdr agent focus`, `cairn `).
- **AC-08** No title contains a UUID.
- **AC-09** A row has exactly one main action, and the name of the action starts with
   a verb.
- **AC-10** A row that is older than 24 hours and has no online agent waiting, and a
    row about a stopped agent with no agent waiting, are not in the count of
    the top strip, have no colour, and are in one fold with their number.
- **AC-11** A ledger item whose status is settled, or whose kind is not decision or
    blocker, makes no row.
- **AC-12** When the cause of a row is gone in the store, the row is gone at the next
    update, with no action of the owner.

Line and Station

- **AC-13** A line screen with 12 online agents shows all 12 by 1,100 px at 1280 px.
- **AC-14** Members that are not online take one folded line.
- **AC-15** The numbers of the flow strip equal the assignments of the ledger by
    status.
- **AC-16** "Works on" names its source. For an agent with task text, a prompt line
    and a held request, the task text is shown.
- **AC-17** `/agent/agent-N` shows the same parts for an agent in a campaign and for
    an agent in none.
- **AC-18** An agent whose context room is not known shows "not known" and a reason,
    and is in the count "not known" of Capacity.

Capacity and shift log

- **AC-19** With a quota reading older than its `stale_after_seconds`, the bar is not
    drawn and the row shows the age of the reading.
- **AC-20** A window with 12% left is amber; a window with 16% left is not.
- **AC-21** The number of marks in the context scale plus the number "not known"
    equals the number of agents online.
- **AC-22** The count "landed" of the shift log equals the number of entries of type
    landed in the chosen shift.

States, privacy, cost

- **AC-23** When the stream is cut, within 15 s the mark reads "Not live" with the
    time of the last read, every action is disabled, and no figure changed.
    When the stream returns, the page is live again without a reload.
- **AC-24** With the Herdr read failing, no agent is shown as "needs you" or
    "finished", the plant names the failed source, and deliveries still
    update.
- **AC-25** With no online session the page says so and shows no bar segments, and
    "Needs you" and the shift log are still there.
- **AC-26** The page makes no request to another host. A test loads every screen
    with the network closed except for the server.
- **AC-27** A summary that holds markup is shown as text.
- **AC-28** No address and no key of the browser's storage holds a summary, a task
    text or a prompt line.
- **AC-29** The body of a message is not in any answer of the server until the owner
    opens that message.
- **AC-30** On the seed, 95 of 100 plant reads take at most 250 ms of server time.
- **AC-31** With no browser connected the server reads neither the store, nor Herdr,
    nor the transcripts, nor quota.
- **AC-32** Every control can be reached and used with the keyboard and has a visible
    focus. A control is at least 24 by 24 px, and a button at 390 px at least
    44 px high.
- **AC-37** No screen scrolls sideways at 390 by 844 px or at 320 by 568 px.
- **AC-38** In the light and in the dark theme, text has a contrast of at least 4.5
    to 1 and the outline of each mark, bar and control at least 3 to 1.
- **AC-39** With colour removed from the page (a grey filter), the five states and
    the two kinds of row type can still be told apart.
- **AC-40** While nothing changes in the store, no live region of the page changes.
- **AC-41** An agent at 92% by a measurement that is three days old has no red and
    is not in the count of agents low on context room; the same agent with a
    measurement of ten minutes ago is.
- **AC-42** Every measured share on the page (context room, quota) is drawn as a bar
    with a mark at its limit.
- **AC-43** An agent that sent a request to another agent and has no reply is listed
    as waiting on that agent, with no registered wait in the store.
- **AC-44** No state that is normal is drawn in a colour other than black or grey.
- **AC-33** Before a slice is reported done, its first screen has been looked at on
    the owner's live data at 1280 px and at 390 px, and its height is written
    in the work item.

## 8. Slices

Each slice is one Plane item under CAIRN-826. Each can be shown to the owner
when it is done. The old page stays reachable until slice 9.

| # | Title | What to build | Acceptance | Depends on |
| --- | --- | --- | --- | --- |
| 1 | Plant: one first screen for the whole plant | The read N1 and its stream. The top strip. The band "The plant now" without the figures for capacity and landings. The lines with their marks and the block of idle lines. It replaces the landing page. Folds in CAIRN-874. | AC-01 to AC-06, AC-30, AC-31, AC-33, AC-34 | CAIRN-906 for a true count. |
| 2 | Needs you: one list for the plant | The read N2. Current and standing rows. The screen with its three groups, the detail and the sheet. The four rows on Plant. Titles that a person can read (CAIRN-894). No command anywhere. | AC-07 to AC-12, AC-33, AC-35, AC-36 | 1. |
| 3 | Line: flow, gates and twelve agents on one screen | The line screen for a campaign and for a project. Flow strip, gates, the agent rows, waits from open requests, the fold for offline members (CAIRN-893). The old campaign addresses lead here. | AC-13 to AC-16, AC-33, AC-43 | 1. |
| 4 | Station: one screen for one agent | The read N3 and the screen, for an agent in a campaign or in none (CAIRN-902). "Works on" with its source (CAIRN-869, CAIRN-892, CAIRN-905, CAIRN-907). The pane by its Herdr names (N8). | AC-16 to AC-18, AC-33 | 1. |
| 5 | Capacity: context room and hands | The context scale, the rows at 90% by a fresh measurement, the count of unknown (CAIRN-866), the table of hands. The figure "Capacity" on Plant, without quota. | AC-18, AC-21, AC-33, AC-41, AC-42 | 1. |
| 6 | Shift log: what happened | The read N4 and the screen, without landings. The figure "Landed this shift" on Plant shows completed assignments, settled decisions and replies. | AC-22, AC-33 | 1. |
| 7 | States: one freshness mark, honest failures | The mark and its list of sources, the two bands, the rules of section 4 for every screen. Tests for stale, degraded, empty and no agents. | AC-23 to AC-25, AC-40 | 1 to 6. |
| 8 | Quota and tokens on Capacity | The read N5 with its own loop and age. The quota band and the token band, with a link to the usage page. The quota part of the figure "Capacity". The map of N7 and the agents online for each subscription. | AC-19, AC-20, AC-33, AC-42 | 5; owner decision 1. |
| 9 | Remove the old page | Delete the parts listed in section 6. Update `docs/swarm-view.md` and the browser fixture. Check privacy, contrast, sizes and keyboard use on every screen. | AC-26 to AC-29, AC-32, AC-37 to AC-39, AC-44 | 1 to 7. |
| 10 | Landings in the shift log | The landing tool publishes one notice for each landing to a topic that wakes nobody (work outside this repository). Entries of type landed. The count on Plant. | AC-22, AC-33 | 6; owner decision 2. |
| 11 | Write, cancel and reply for every agent | Send and cancel for an agent in no campaign (CAIRN-902); reply to a request (CAIRN-867). | AC-09 | 2 and 4; owner decision 3. |
| 12 | Acknowledge old deliveries at once | One action for the owner's own deliveries that are older than 7 days (CAIRN-873). | AC-09, AC-10 | 2; owner decision 4. |
| 13 | Show in Herdr | The action, and the change of one sentence in decision 0022 and in `docs/swarm-view.md`. | AC-07 | 4; owner decision 5. |

Slices 2 to 6 do not depend on each other. Slices 8 and 10 to 13 are built
only after their decision. Outside these slices and already tracked:
CAIRN-906 (helper conversations that have ended) and CAIRN-874 (the slow
read), which slice 1 needs.

## 9. Decisions for the owner

1. **May the page show quota and token use?** The server would read two
   services of the host on loopback, as it reads Herdr: on its own loop, with
   its own age, storing nothing. Without it the page cannot say what is left
   or what it costs. Recommended: **yes**, with a link to the usage page for
   the detail.
2. **How does the page learn what landed on trunk?** Agents in no campaign
   write no ledger, and they are most of the plant. Either the landing tool
   tells Cairn with one notice for each landing, to a topic that wakes
   nobody; or the swarm server reads local git. Recommended: **the landing
   tool tells Cairn.** Cairn then stays a store and reads no repository.
3. **May the owner write to, cancel for, and reply to every agent from the
   page?** Today send and cancel need a campaign, and there is no reply
   (CAIRN-902, CAIRN-867). These are operations that Cairn has, opened for
   agents in no campaign. Recommended: **yes to all three.**
4. **What happens to the old rows?** About 60 rows on the live store are
   older than 7 days; 15 of them are deliveries to the owner that can only be
   acknowledged one by one (CAIRN-873). Recommended: **one action that
   acknowledges the owner's own deliveries older than 7 days; every other old
   row stays folded and uncounted** until its cause is cleared.
5. **May one click show an agent's pane in Herdr?** It changes one sentence
   of the boundary: the view would focus a pane, and still send no keys and
   start or stop nothing. Recommended: **yes, focus only.** If no, the page
   names the pane as Herdr does and offers no action.

## 10. What we rejected and why

1. A graph of who talks to whom: at 100 agents it is a knot. A list of pairs,
   longest wait first, answers the question.
2. A board of tracker items: Plane is the tracker of record (decision 0022).
3. Buttons to start, stop, restart or compact an agent: Cairn does not act.
4. Showing what is on an agent's screen: private text, and Herdr's job.
5. Prices in dollars: not known. The subscriptions are flat; cost is quota
   used.
6. One health score for the plant: an invented number that nobody can check.
7. A card with a picture for each agent: one hundred cards are ten screens.
8. Sound, blinking or push messages: they teach the owner to ignore the
   page. The board calls; the page informs.
9. A dark "mission control" look with many colours: colour is kept for
   trouble, and the page follows the system's light or dark setting.
10. Setting a row aside for some hours, and charts of throughput over time:
    both need new stored state. The 24-hour rule and the fold do most of the
    first; the second waits for a need.
