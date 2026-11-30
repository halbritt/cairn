# Swarm view as a factory control room

Status: **version 2, 2026-11-29, repaired after review round 1.** Work:
CAIRN-826. Campaign: `swarm-factory-ui`. This is a design. It builds nothing
and changes no running system. Its evidence is the campaign's research
digest (Cairn record `bdc434c6-a040-4443-a5d8-df7e1be44d8a`, version 12) and
the lead's own looks at the live page; where a number comes from the digest
the text says so.

The owner runs 50 to 100 coding agents and has opened the swarm view twice.
The verdicts, word for word: "wow, that swarm view is shit." and "the UI is
not great and should reflect a good software factory UI." This document says
what the page becomes: the control room of a software factory. The
[prototype](swarm-factory-ui-prototype/index.html) shows it with invented
data. When the two disagree, the prototype shows the intent and this document
is corrected.

This document holds no measured number of the prototype. The checks that were
run on the prototype, and their results, are in
[`checks.md`](swarm-factory-ui-prototype/checks.md). Round 1 produced no
answer of a test reader that could be scored, so this document claims no
reading accuracy and no reading time.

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

Two of the questions get an honest part of an answer. For question 5 the
page shows what happened (completed, decided, answered, started) and says
that it cannot yet tell what landed on trunk. For question 6 the page shows
quota and tokens. It knows no price, so it names no cost in money.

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

1. **The plant comes first.** The first screen counts every online session
   once, in a campaign or not. A campaign is one line of the plant, not a
   separate page with its own totals.
2. **Quiet when normal.** The page is grey and black. Colour means that
   something is abnormal: amber for "needs you", red for "stopped". A plant
   with no trouble shows no colour. Each state also has its own shape and
   its own word, so that colour is never the only sign.
3. **Trouble sorts to the top.** Every list puts what waits on the owner or
   is stuck first, then what works, then what is idle. Idle and old things
   are counted and folded. An open decision for the owner is never folded.
4. **One row, one line, one action.** A row says what, where and since when.
   Its action is a link or a button with a verb on it.
5. **Every call can be answered.** A row is in "Needs you" only when the
   owner can do something about it. An entry of the activity list or an
   agent's own note is never a call on the owner.
6. **The page says what it does not know.** A value that is old, missing,
   capped or unreadable is drawn as such, with its age or its reason. It is
   never drawn as zero or as "fine". A count that is known to be incomplete
   says so beside the number.
7. **Dense, and the same on a phone.** The agents of a line are one small
   picture with one sentence of counts, so the first screen at 1280 px holds
   the totals, the calls on the owner and the lines with trouble for a plant
   of one hundred agents. At 390 px the same parts stack in the same order.
8. **Read first.** The page reads the store and the host. It writes only
   when the owner uses an action. Each action is an operation that Cairn
   has today. A wider use of an operation is an owner decision.
9. **Few parts.** A part that does not answer one of the six questions is
   cut. [Section 10](#10-what-we-rejected-and-why) names what was cut.

### The census

The plant has one count: **unique online sessions**. Every figure that
counts agents is a part of this count.

- A session is counted once, by its session ID at its current execution.
  Two rows for one session are one agent.
- A session is in exactly one line. The first rule that holds gives the
  line:
  1. It is an active member of an active campaign: that campaign. A session
     in two such campaigns is counted in the campaign that it joined last.
     The other campaign names it as "also in this line, counted in NAME" and
     does not count it.
  2. Else it reports a project: the line of that project.
  3. Else: the line "no project".
- A line has a stable ID: `campaign:NAME`, `project:NAME`, and `no-project`
  for the third rule. The ID does not change when agents come and go. The
  address of a line and every count of a line use this ID.
- Sessions that are stopped or offline are not in the census. A line counts
  them apart ("+2 offline").
- A helper conversation is not an agent. It is drawn under its parent, on
  the screen of that parent, and is not counted. Today Cairn keeps a helper
  conversation online while its client lives, also after it has ended
  (CAIRN-906). The page does not hide sessions by a guess of its own. While
  CAIRN-906 is open, a helper conversation is counted as an agent and the
  plant says so beside its total: "37 helper conversations are counted as
  agents". The count is visibly incomplete, not silently wrong.
- A read that is capped says so: "at least 100 agents".

The census must add up. These sums are checked on every read, and a sum
that fails is shown as a failed source, not as a number:

- the sum of the lines equals the total;
- the sum of the five states equals the total;
- the sum of the subscriptions, plus "subscription not known", equals the
  total;
- the four bands of context room, plus "historic", plus "not known", equal
  the total.

The prototype checks these sums on its own data, also in its state with 100
agents; the results are in
[`checks.md`](swarm-factory-ui-prototype/checks.md).

### The factory model

Each factory term names an object that exists today.

| Factory term | Real object | Where it lives |
| --- | --- | --- |
| Plant | The collection: every unique online session of every project on the host. | `agent_session` rows that are online, one for each `agent_id`. |
| Line | A group of agents with one purpose, as the census rule gives it: a campaign, a project, or "no project". | `agent_team_campaign` and its active members; else the session's `project`. |
| Station | One agent session: `agent-N`, its harness and model, its pane. | `agent_session`; the Herdr pane, read live. |
| State of a station | Needs you, stalled, working, finished, idle. Offline stations are counted, not drawn. | See [the rule](#state-of-a-station). |
| Work in progress | What a station holds now: a leased request, an open assignment, the task that it reported. | Leased `agent_delivery` rows; open `campaign_ledger_item` rows of kind assignment; task text or prompt line. |
| Assignments of a line | One line of words: the assignments by status. It is a list of counts, not a measure of progress. | `campaign_ledger_item` of kind assignment. A project line has none. |
| Custody | What an agent holds: a delivery that it has leased, or that a wake holds for it. | Leased and held `agent_delivery` rows. |
| Queue | Work that waits for a station: pending deliveries, and the age of the oldest. | Pending `agent_delivery` rows. |
| Open request | A request to a named recipient that the recipient has not answered with a reply that names the request. | Deliveries of kind request and the responses that name them as cause (read N9). |
| Registered wait | A wait that an agent registered on an event. Today the store holds none. | `agent_wait` and its dependency event. |
| Quality gate | A point where work stops until someone decides: an open decision, a blocker, a hold, a checkpoint, a handoff that is due. | `campaign_ledger_item` of kind decision, blocker and hold; `agent_overdue_checkpoint` and `expect_by` of a request; the handoff check. |
| Andon | A call for help, in two steps as on a factory line: a call (amber) asks for the owner while work goes on; a stop (red) means that something no longer moves. The list "Needs you" is the andon board. | The twelve row types of "What needs the owner" in [swarm view](../swarm-view.md). |
| Capacity | What is left to work with: the context room of each station, the quota of each subscription, the tokens used in a period. | Context room: the transcript reader. Quota and tokens: two new reads (owner decision 1). |
| Shift activity | What happened in the shift: what was completed, decided, answered, started and handed over. Landings are not in it until owner decision 2. | Timestamped sources only; see [section 3](#3-element-trace). |
| Shift | A window of time on the activity: the last 8 hours, 24 hours or 7 days. | A choice on the page. Nothing is stored. |

The page speaks to the owner in plain words: "Needs you", not "andon";
"agent", not "station". The factory terms name the parts in this document
and three of them are on the page: plant, line and shift activity.

Four words that the page never mixes:

- **Turn ended**: Herdr reports that the agent ended its turn. The state
  "finished" means this and nothing more.
- **Completed**: an assignment of the ledger has the status completed.
- **Landed**: a commit is on trunk, by evidence from the landing tool. The
  page has no such evidence today.
- **Idle**: the session is online and no other state holds. It is what the
  session and the pane report, not a promise that the agent is free.

### State of a station

One state for each online session. The first rule that holds gives the state.

| State | Rule | Mark |
| --- | --- | --- |
| Needs you | Herdr reports the pane as `blocked`, or the host reports `owner_turn_required` for the session. | Amber diamond. |
| Stalled | The session meets `pending_starved` or `hold_stalled`, the checks that Cairn already has. | Red square with a cross. |
| Working | Herdr reports the pane as `working`. With no pane on this host: the session reported itself busy. | Solid dark square. |
| Finished | Herdr reports the pane as `done`: the agent ended its turn and its output has not been looked at. | Hollow square with a dot. |
| Idle | Every other online session. | Hollow square. |

A mark is a picture, not a control. The marks of one line are one picture
with one sentence beside it: "9 agents: 1 needs you, 4 working, 4 idle".
A mark has no link, no hover text and no keyboard stop. The name of the
line is the link, and the line screen lists every agent by name.

The age of a state is shown only where a source dates its start. The time
of a pane read says when the pane was read, not when the state began. With
no dated start the row says "working, seen 14:02", not "working for 2 h".

A session that is stopped or offline has no mark. Its line counts it ("+2
offline") and the line screen lists it in a fold.

## 2. Screens

Six screens, one address each. Every screen has the same top strip.

| Screen | Address | Question it answers |
| --- | --- | --- |
| Plant | `/` | What is the plant doing? Where is it stuck? |
| Needs you | `/needs` | What can I advance? |
| Line | `/line/ID` | Who works on what in this line? Who has no reply yet? |
| Station | `/agent/agent-N` | What is this agent doing, holding and waiting for? |
| Capacity | `/capacity` | Who is low on context room? What quota is left? |
| Shift activity | `/shift` | What happened in this shift? |

An address holds a screen name, a line ID or an agent label. It may also
hold the key of one chosen row: a type and an ID. It never holds text from
the store. The present addresses (`/?campaign=NAME`) lead to the line
screen of that campaign.

Every screen has one main heading with its name and a heading for each
part, so that a screen reader can list the parts.

### Top strip

One line, fixed to the top of every screen.

- At 1280 px: the word "Plant", which is the one link to the plant; the
  three other screens Needs you (with its count), Capacity and Shift
  activity; the freshness control on the right.
- At 390 px: the name of the screen and the freshness control. The four
  screens are a bar at the bottom of the screen, where a thumb reaches them.
  Each target is at least 44 px high. The page keeps room below its last
  row, so that a link with keyboard focus is never under the bar.
- At 320 px the strip is still one line. The words of the freshness control
  shorten ("Live", "Not live 14:26"); the full words are in its list.
- The freshness control reads "Live, read 2 s ago" in grey. It turns amber
  and changes its words when a source is old or failed
  ([section 4](#4-states)). It is at least 44 px high at 390 px. It opens a
  list of every source with its own age and status: the store, pane state,
  context room, quota and tokens. Escape closes the list and focus returns
  to the control. The control is not a live region: a screen reader hears
  it when its state changes, not on every tick.

### Plant

First screen at 1280 by 800 px, top to bottom:

1. **The plant now**, one band. On the left: the census ("100 agents online
   in 13 lines"), with the sentence about helper conversations when it
   applies; one bar that splits the agents by state, with the five numbers
   and their words below it. Each part of the bar has its own pattern, and
   the numbers below are the text of the bar. On the right, three figures,
   each a link to its screen:
   - "Needs you": the number of current rows; how many of them are open
     decisions or questions for the owner; the number of agents that wait;
     the age of the oldest row, which is a link to that row.
   - "Capacity": the agent with the highest fresh fill of its context
     window, by name ("agent-4107, 92% used, measured 1 min ago"); the
     number of agents at risk and the number whose fill is not known. After
     owner decision 1 also the least quota that is left, in words ("8% left
     of the weekly window, read 4 min ago").
   - "Shift activity": the number of completed assignments, decisions and
     replies in the last 8 hours, each from its own count. It says "landed:
     not available".
2. **Needs you**, at most four rows, in the order of the screen "Needs you".
   Each row: type, title, line and agent, age, number waiting, one action.
   An open decision or question for the owner is always among the four,
   whatever else is in the list. Rows with one cause share one row ("6
   deliveries failed with the same code", with the age of the oldest), so
   that one cause cannot fill the four places. A row opens its own detail on
   the screen "Needs you". A link leads to the full list and says how many
   current rows are not shown. With no row this is one grey line: "Nothing
   needs you."
3. **Lines**, one row for each line, trouble first. Each row: the name,
   which is the link; the marks as one picture with its sentence of counts;
   in colour, the agents that need the owner or are stalled; the queue
   (items that wait, and the age of the oldest); the agent with the highest
   fresh fill of its context window, as "agent-4107 92% used"; the time of
   the last activity. A fill that was measured more than 24 hours ago is
   never the figure of a line.
4. **Idle lines**, one block below the rows. A line is idle when every agent
   in it is idle, none is at 90% of its context window by a fresh
   measurement, nothing waits in a queue and no row needs the owner; a
   campaign with no agent online is idle too. With three or more such lines
   they are drawn together, each as its name, its marks and its number, side
   by side. The live plant has a long tail of projects with one idle agent;
   this block is where they go.

Below the first screen at 1280 px: the three newest entries of the shift
activity with a link to the rest; and the open requests that are oldest, at
most five, as pairs in plain words ("agent-4102 has no reply yet from
agent-4107, 1 h 04"), each a link to the sender.

First screen at 390 by 844 px: the top strip; the census and the bar of
states with its numbers; the three figures; two rows of "Needs you", each of
up to three lines, with a link that says how many current rows are not shown
("3 more need you"); then at least two lines, each as a block: name and last
time, the marks with their sentence, the counts. The bar of screens is at
the bottom. The phone shows no preview of the shift activity. With a failed
source the band under the strip is one line, so that two lines of the plant
stay on the first screen.

The budget for the height of Plant is in [section 6](#performance-budget).

Checked against the live plant. On 2026-11-29 at 17:45 PST the lead fed
version 1 of the prototype with the live reads, privately and for a look
only (63 agents in 15 lines, 7 rows that need the owner), beside today's
landing page of 3,601 px and 7,229 px. That look found two rules that the
invented data had not shown: the idle lines, and the shared row for rows
with one cause.

### Needs you

First screen at 1280 px: a headline ("10 rows need you: 2 decisions for
you, 4 agents wait"). Then the rows in three groups, named by what the owner
does:

- **Answer**: a question on the board, a request or a reply sent to the
  owner, a decision, a workstream decision.
- **Unblock**: an agent that waits for the owner's turn in its pane, an
  escalation.
- **Look at**: a stalled agent, failed deliveries, a wait that timed out, a
  missed checkpoint, work in the inbox of a stopped agent, a handoff that is
  due.

Current and standing rows.

- An open decision or question for the owner is **current** until it is
  settled, expired or given to someone else. Age does not fold it, and it
  does not need an agent that waits. These rows are the owner's gates.
- Every other row is current when it opened in the last 24 hours, or when at
  least one agent waits.
- A row that is older than 24 hours with no agent waiting is **standing**.
  A row about a stopped agent with no agent waiting is standing from the
  start.
- Standing rows are in one fold at the end, grey, and in no count. The fold
  opens into its rows, by type, and each row still opens its detail. The
  same rows are folded on Plant, on "Needs you", on the line screen and in
  the count of the top strip.

Today the page draws the line at 7 days, and on the live store every one of
its 67 rows is older than a day (digest). Alarm practice in control rooms
asks for few alarms that stand for more than a day; the fold is where such
rows go until their cause is cleared.

"Waiting" is a count of distinct online agents. An agent waits on a row
when it sent a request to the subject of the row and has no reply that
names the request, or when it has a registered wait on it
([section 3](#waits-five-separate-things)). An agent is counted once for a
row and once in the headline. The page never makes up an agent that waits:
with no such evidence the row shows no number. When the read behind the
number is capped the number says "3 or more".

Rows with the same cause are one row with their number, which unfolds. What
"the same cause" means is fixed for each type
([section 3](#rows-of-needs-you)). A gate is never grouped.

The order of rows, here and on Plant: first the owner's gates, most agents
waiting first; then every other row, most agents waiting first, then
"Answer" before "Unblock" before "Look at", then the newest. So a gate
stays in sight when many other rows arrive at once. A row is one line: type,
title, line and agent, age, number waiting.

The type of a row is one or two words: Question, Sent to you, Decision,
Your turn, Escalation, Stalled, Failed, Timed out, Checkpoint, Stopped,
Handoff due. It is amber, or red when something stopped: Stalled, Failed,
Timed out, Stopped. The word carries the meaning; the colour repeats it.

Choosing a row shows the detail of that row beside the list: the title in
full, one or two sentences of what happened, the agents that wait by label,
the main action as a button and one second action. The chosen row is marked
as chosen, also for a screen reader. At 390 px the detail is a sheet that
rises from the bottom. The sheet is a dialog: it has a name, focus moves
into it, Tab stays inside it, and nothing behind it takes focus or a tap.
Escape and "Close" close it and focus returns to the row that opened it. An
update of the page does not close the sheet. When the cause of its row is
gone the sheet says so and stays until the owner closes it.

When pane state cannot be read the screen says in one fixed sentence that
rows of the type "Your turn" may be missing.

A title is a sentence that a person can read without opening the row. A row
about an event with no summary is titled by its sender and kind ("Reply from
agent-4131"), never by a UUID (CAIRN-894). A question on the board is titled
by its sender; the text of the card is not on the page.

### Line

First screen at 1280 px:

1. The header: a way back to the plant; the name; "campaign", "project, no
   campaign" or "no project"; agents online and offline, and the agents that
   are "also in this line" but counted elsewhere; the root and the age of
   the line; the purpose in one line (the campaign's description, which
   unfolds to its full text).
2. For a campaign, one line of words for the assignments by status:
   "Assignments: 3 in progress, 1 in review, 2 planned, 14 completed". No
   boxes and no bar. Then the **gates**: each open decision, blocker, hold
   and checkpoint with its age or its due time. A gate that waits for the
   owner says so in amber and leads to its row in "Needs you".
3. **Agents**, one row each, trouble first: state; label and role; what it
   works on, with the source of that text below it; what it holds and what
   is queued for it; its open requests; context room as a bar with a mark at
   90% and the words "92% used, measured 1 min ago", with the compactions.
   Twelve online agents fit above 1,100 px. Agents that are not online are
   one folded line.

An open request is said in plain words, with its direction: "no reply yet
from agent-4107, 1 h 04". It says that a reply is expected. It does not say
that the sender has stopped work. A request to several agents gives true
counts: "2 of 3 replied", and names who has not. It also says when a
delivery of the group was cancelled ("2 of 3 replied, 1 cancelled"), when
the group is closed ("closed with 2 of 3"), and when the read does not
cover every recipient ("at least 2 of 3"). A registered wait is a separate
line: "registered wait on agent-4107, until 15:00".

Below: the messages of the line, newest first, in a pane that scrolls by
itself and can be reached with the keyboard; and the open requests of the
line as pairs.

A project line has no campaign record. Its screen has the header, the
agents, the messages and the open requests. In place of assignments and
gates it says once that Cairn has no assignments, gates or roles for these
agents.

First screen at 390 by 844 px: the header in two lines; the line of words
for the assignments; the gates as one line with their number, where a gate
that waits for the owner stays its own amber row; then the agents, each a
block of up to four lines. At least one agent that works now is on this
first screen, with its task. When the agents with trouble would fill the
screen, one working agent and its task are named in a line above them.

### Station

One screen for one agent, in a campaign or not. First screen at 1280 px, two
columns.

- Left: **Works on**, the text in large type with its source named; the
  tracker item as a link. **Holds**: the requests that it has leased, with
  the age of each lease. **Queue**: what waits for it, and the age of the
  oldest. **Open requests**: those that it sent and that have no reply yet,
  and those sent to it that it has not answered. **Registered waits**: its
  own, and those of others on it. **Messages**: the newest ones that it sent
  or received.
- Right: **Context room**: "92% used, 8% left" and a bar with a mark at
  90%; tokens used and window; compactions; when it was measured. **Agent**:
  line (and "also in"), role, harness and model, subscription or "not
  known", pane, time online. The pane is named as Herdr names it for a
  person: the number of the workspace and the tab ("Herdr #12 · tab 4"), not
  the pane ID. The page does not focus the pane. **Helper conversations** of
  this agent, as a count and a list. Then the action "Write to agent-N".

Holding is not a fault. A row says "holds one request for 3 h". The words
"stalled" and "starved" appear only when the check of that name holds.

"Works on" takes the first of these that exists, and always says which:
the open assignment that the agent owns in the ledger of its line; the task
text that the agent reported; the first line of the newest prompt that the
owner typed (CAIRN-892, with CAIRN-905 for conversations that an agent
started, and CAIRN-907 for two more harnesses); the request that it holds;
the newest message that it sent.
With none: "Nothing reported", and why. The generated ledger counts are not
task text (CAIRN-869).

When the fill of the window cannot be measured, the screen says "not
known" and why. The one figure that Cairn has by itself, what Cairn added
since the last compaction, is named as that. It is not shown as the fill.

At 390 px the two columns stack, the left one first.

### Capacity

First screen at 1280 by 800 px and at 390 by 844 px. The first part is on
the first screen at both widths.

1. **Context at risk.** One row for each online agent at 90% or more of its
   window by a measurement of the last 24 hours, highest first: label, line,
   "92% used", "measured 1 min ago", compactions, state. The label is the
   link to the agent. With more than five rows a link leads to the rest.
   With none: "No agent is at 90% or more by a fresh measurement."
2. **Context room of the plant**, as counts in four bands: under 50%, 50 to
   75%, 75 to 90%, 90% and more. Only fresh measurements are in the bands.
   Two more counts stand apart: "historic", for a measurement older than 24
   hours, with the age of the oldest; and "not known", with the reasons
   (CAIRN-866). The six counts add up to the census. A historic or unknown
   fill is not counted as fine, and it raises no colour. On the live store
   46 of 60 measurements are older than a day (digest).
3. **Quota of each subscription** (owner decision 1). One row for each
   subscription: its name, its harness, and the agents online that use it.
   These counts and the row "subscription not known" add up to the census.
   For each window, in words: what is used and what is left, in percent of
   that window; the window by name ("5-hour window", "weekly window"); what
   it applies to, when the service says so; when it resets; and the age of
   the reading. "38% used, 62% left of the weekly window, resets in 3 d 4 h,
   read 4 min ago". Under 15% left the row is amber. A bar has a tick for
   the share of the window that has passed only when the service names the
   length of the window. A window that the service does not name is still
   shown, with its number: "39% left of a window that the service does not
   name". The page does not guess its period or its model. A reading that
   is too old shows no bar: the last reading in words, and its age. A
   reading whose window has reset since is shown as historic.
4. **Tokens** (owner decision 1). One total with its scope and unit: "41.2
   million tokens, all harnesses on this host". Its period, with the UTC
   boundaries by name: "24 full hours, 28 Nov 03:00 to 29 Nov 03:00 UTC".
   This is a sum of UTC hours, not an exact rolling 24 hours, and the page
   says so. Its fidelity, as the token service reports it. Its own age. A
   link opens the usage page of the host for the detail. No graph by
   harness.

The band says once: Cairn knows no prices. Quota left and tokens used are
two different measures, and neither is a cost in money.

The reading of quota and the reading of tokens have separate ages and fail
apart. One can be shown while the other is "not readable".

At 390 px the parts stack in this order. A quota row is a block with its
words in full.

### Shift activity

First screen at 1280 px: the choice of shift (8 hours, 24 hours, 7 days),
with the start and the end of the period as clock times; one line of totals
for the whole period (assignments completed, decided, replies, started,
stopped); a filter by type; then the entries, newest first, one line each:
time, type, line, agent, what happened, and the tracker item as a link.

- Each total comes from its own count over the whole period. The list holds
  at most 500 entries. When the period has more, the total is larger than
  the list, and the list says "500 of 1,204 shown".
- Types of entry: completed; decided; reply; started; stopped; handoff;
  compaction; an action of the owner. Each type has one timestamped source
  ([section 3](#entries-of-shift-activity)).
- Where a type has no such source, or has one only from some day on, the
  totals say "not available", or "not available before" that day. They
  never say 0 for what is not known. Landed has no source today.
- The page keeps three things apart. **Reported**: an agent said in a
  message that something is done; this is a reply and nothing more.
  **Completed**: an assignment of the ledger got the status completed.
  **Landed**: a commit is on trunk. Until owner decision 2 this screen has
  no entry and no count of landings; it says "landed: not available".
- The first line of a prompt is never in this list.

At 390 px each entry is a block of two lines, and the totals wrap.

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

New reads. None needs a new table, and none stores what it reads. Each read
sends only the fields that its screen may show
([section 6](#fields-that-may-leave-the-server)).

| Read | What it is | Why |
| --- | --- | --- |
| N1 plant | One read for the first screen, over every online session: for each session its ID, label, line ID, "also in", the facts of its state and its queue counts; for each line its counts; the totals; the coverage (helper conversations counted as agents, capped reads). Built from the queries of E1 and E2. Also sent on a stream (`GET /api/swarm/stream` with no campaign) when it changes. | Today the landing read leaves out campaign members, and it costs about one second (CAIRN-874). |
| N2 needs | The rows of "Needs you" for the whole plant in one list: for each row its typed key, type, line, whether it is a gate, its cause for grouping, since when, the agents that wait by label, and the coverage of that count. From the rows of E1 and of every active campaign's E2. | Today the rows are split over the landing page and each campaign page. |
| N3 agent | The detail of one session by label, in a campaign or not: session, custody, queue, open requests, registered waits, context room, its helper conversations, its newest messages. | Today the detail is inside E1 or E2, by where the session belongs. |
| N4 shift | Entries since a time, newest first, at most 500, each with a typed identity; and, apart from the list, one count for each type over the whole period. Only the sources of the table "Entries of shift activity". | "What happened" has no read today. |
| N5 quota and tokens | Two services of the host, read on loopback, each by its own reader with its own age and status. The usage service (`agent-usage-quota-observations/1`): for each account its windows with `remaining_percent`, `resets_at`, `duration_seconds`, `freshness`, and whether the window could be named. The token service (`token-dashboard.daily-burn.v1`): tokens by UTC hour and day, with `fidelities`. The targets are names in the server's configuration, with no credentials. Each answer is bounded in size and in time. | Capacity. **Owner decision 1.** |
| N6 landing evidence | One notice for each push to trunk that succeeded, published after the push by the landing tool (`git-land`), a trusted producer: project, commit hash, first line, agent. The notice wakes nobody and is not recalled into any prompt. The other way, reading local git from the server, is not recommended. | "What landed" in the plain sense. **Owner decision 2.** Not on the default page before that. |
| N7 subscription of a session | The binding of each session (`agent_session.binding`, in the store today) and a map from binding to the account name of the usage service. The map is a file that the server reads at start; it holds names, no credentials. A binding with no entry is counted under "subscription not known". | To say which agents a low quota will stop, and to make the counts by subscription add up to the census. Built with N5. |
| N8 names of panes | The number and label of the Herdr workspace and tab of a pane, read with the pane state (an addition to E3). | So that a pane is named as the owner sees it in Herdr. |
| N9 requests and replies | For each open request in the scope of the screen: the request event, the sender, every recipient with the state of its delivery, whether a reply from that recipient names the request as its cause, the state of the response group (open, closed, cancelled), `expect_by`, and whether the read covers every recipient. Scoped as the screen is: one line, one agent, or the plant's oldest. | The capped lists of recent deliveries in E1 and E2 do not prove who has replied. |

### Waits: five separate things

The page keeps five things apart, in its words and in its data. None is
worked out from another.

| Thing | What it is | Its age starts at | Words on the page |
| --- | --- | --- | --- |
| Custody | A delivery that an agent has leased, or that a wake or a native attempt holds for it. It says who holds the work. | The time of the lease. | "holds one request for 3 h" |
| Queue age | The age of the oldest eligible pending delivery to an agent. It counts eligible pending deliveries only. It does not say that anyone waits. | The time the delivery became pending. | "2 queued, oldest 40 min" |
| Directed request with no reply yet | A request to one named recipient, with no causal reply from that recipient, whose obligation is still open. It stays open when the recipient took or completed the delivery without a reply. It closes when the request is cancelled, expired or superseded, or its group closes. | The time of the request event. | "no reply yet from agent-4107, 1 h 04" |
| Causal reply | An event of kind response that names the request as its cause and whose publisher is a recipient of the request. An acknowledgement, a lease or a completed delivery is not a reply. | The time of the response event. | "replied 14:02" |
| Registered wait | A row of `agent_wait` in the state waiting: its owner, its dependency event, whether it waits for a direct reply or for the closure of a group, and its deadline. | The time it was registered. | "registered wait on agent-4107, until 15:00" |

Rules:

- A count always has its true denominator. A queue age with no eligible
  delivery is not shown. A capped or unreadable read is shown as "or more"
  or "not known", never as a full count.
- A request with no reply is evidence that a reply is expected. The page
  does not call the sender blocked. Only the checks `pending_starved` and
  `hold_stalled` make an agent "stalled".
- **Fan-in.** For a request to several recipients the count is "replied of
  recipients", from the identity of each recipient and of each causal reply.
  The recipients that have not replied are named. A cancelled delivery, a
  closed group and a read that misses a recipient are each said in words.
- The page shows direct relationships only: this sender, this recipient.
  It does not rank by chains of waits; the age of a message or membership
  of a line does not prove such a chain.

### Rows of "Needs you"

Each row has a typed key, so that a row is the same row on every screen and
after every update. Rows are grouped only as this table says.

| Type | Key | Grouped as one cause when | Gate |
| --- | --- | --- | --- |
| Question | The board question. | Never. | Yes. |
| Decision | The ledger item: campaign, kind, item key. | Never. | Yes. |
| Sent to you | The delivery to the owner. | Never. They are shown in the order of the owner's inbox. | No. It is current while its sender waits. |
| Your turn | The session. | Never. | No. |
| Escalation | The ledger blocker. | Never. | No. |
| Stalled | The session and the check. | Same check in the same line. | No. |
| Failed | The failure code, as today. | Same code. | No. |
| Timed out | The wait. | Same dependency event. | No. |
| Checkpoint | The request with its `expect_by`. | Same line. | No. |
| Stopped | The stopped session. | Always one row for all, with their number. | No. |
| Handoff due | The campaign. | Never. | No. |

The agents that wait on a row are the union of two sets of online agents:
the senders of a directed request to the subject of the row with no reply
yet, and the owners of a registered wait on it. For "Sent to you" the
subject is the owner and the agent that waits is the sender, when it is
online. Where a type has no subject that an agent can address, the row
shows no number.

### Entries of shift activity

An entry exists only when a source gives its time. A ledger item's
`updated_at` says when the item last changed, for any reason. It cannot
date a past change, and neither can the latest state of a session or a
counter that only grows.

| Type | Timestamped source | Identity of the entry | Today |
| --- | --- | --- | --- |
| Reply | An `agent_event` of kind response; the time of the event. | The event. | Available. |
| Completed | The event that the ledger journal links to the assignment (`ledger[].event_id`) at the change to completed; the time of that event. | The item and that event. | Available for the newest change of an item. An older change, and an item with no linked event: not available. |
| Decided | The same, for a decision that became settled. | The item and that event. | As "Completed". |
| Started | `agent_session.started_at`. | The session. | Available. |
| Handoff | The coordinator handoff record; its `created_at`. | The handoff. | Available. |
| Action of the owner | The event that the action published. | The event. | Available for "Write". Not available for acknowledge and cancel. |
| Stopped | The end of the session's registration interval, which an explicit stop closes. | The session and that end. | Available for an explicit stop. A session that only lost its heartbeat has no end time and gets no entry. |
| Compaction | A `PreCompact` capture row of the session; else the session's first compaction time when its counter says exactly one. | The session and that time. | Available where the harness reports it. A counter alone dates nothing: not available. |
| Landed | N6. | The project and the commit hash. | Not available. From the day of owner decision 2 and the first notice of the trusted producer. |

- **Complete history of the ledger.** The link from an item to an event is
  replaced by the next change. A proposed item records each change of status
  as its own journal event. From that day, called the cutover, every
  completion and decision has an entry. Before it the page says "before
  DATE: not available" at the end of the list.
- **Idempotence.** An entry is known by its type and the identity in the
  table. The same source read twice, or sent twice on the stream, gives one
  entry and counts once. Two real changes of one item are two entries.
- **Edits after the fact.** An edit of a completed item does not move its
  entry and does not make a second one.

### Elements

| Screen | Element | Source |
| --- | --- | --- |
| Top strip | Count on "Needs you" | N2, current rows. |
| Top strip | Freshness control and its list | `tick.db_observed_at`; `observed_at` and `status` of E3 for panes and for windows; the age and status of each reader of N5. |
| Plant | Census: agents online, lines, helper sentence | N1. |
| Plant | Bar and numbers by state | N1 with E3 `herdr.panes[].agent_status`; the rule in section 1. |
| Plant | Figure "Needs you": rows, gates, agents waiting, oldest | N2: `since`, gate, waiting agents. |
| Plant | Figure "Capacity": highest fresh fill, at risk, not known | E3 `window.windows[]` with `measured_at`; `window.unknown`. |
| Plant | Figure "Capacity": least quota left | N5, the usage reader. |
| Plant | Figure "Shift activity" | N4, the counts for 8 hours. |
| Plant | Four rows of "Needs you" | N2: key, type, title, since, waiting agents, action. |
| Plant | Line row: name, kind | N1: line ID and name. |
| Plant | Line row: marks and sentence | N1 and E3, one mark for each online session of the line. |
| Plant | Line row: offline count | N1: members that are not online. |
| Plant | Line row: queue | `flow.by_member[].pending`, `oldest_pending`, summed for the line. |
| Plant | Line row: highest fresh fill | E3 `window.windows`, fresh measurements only. |
| Plant | Line row: last activity | N4, newest entry of the line. |
| Plant | Oldest open requests | N9 for the plant. |
| Needs you | Rows, groups, counts, gates | N2. The group is a fixed map from the row type. |
| Needs you | Agents that wait | N2, from N9 and `flow.waits`. |
| Needs you | Standing rows | N2, listed by type. |
| Needs you | Detail of a row | N2 for the fixed sentences and labels; E4 when the owner opens the message. |
| Line | Name, purpose, root, age, "also in" | E2 `campaign` (`description`, `root_agent`, `created_at`); N1. |
| Line | Assignments by status | E2 `ledger` where `kind` is assignment, counted by `status`. |
| Line | Gates | E2 `ledger` of kind decision, blocker, hold where open; `handoff`; requests with `expect_by`; `needs_you` rows of type missed checkpoint. |
| Line | Agent row: state | E2 `members[].session` with E3; the rule in section 1. |
| Line | Agent row: label, role | `members[].label`, `role_label`. |
| Line | Agent row: works on | `ledger` assignment that the agent owns; `session.task_summary`; E6; leased delivery in `flow`; `last_sent`. |
| Line | Agent row: custody and queue | `members[].holds`; `flow.by_member[]` (`leased`, `held`, `pending`, `oldest_pending`). |
| Line | Agent row: open requests and fan-in | N9 for the line. |
| Line | Agent row: registered waits | `flow.waits`; `flow.by_member[].waits_on`. |
| Line | Agent row: context room | E3 `window.windows[]`; `context_room.by_agent[].compactions`. |
| Line | Messages | E5, or `events` of E1 for a project line. |
| Line (project) | Agents, messages | E1 `agents`, `flow`, `events`, by `session.project`. |
| Station | All parts | N3; pane from E3 `herdr.panes[]` and N8. |
| Station | Tracker link | `plane_issues`, with `--plane-url`. |
| Station | Subscription | N7. |
| Capacity | Context at risk, bands, historic, not known | E3 `window`; `measured_at` decides fresh or historic; N1 for the census. |
| Capacity | Quota rows | N5, the usage reader; agents online for each: N7 and N1. |
| Capacity | Tick for time passed | N5: `resets_at` and `duration_seconds`, only for a named window. |
| Capacity | Token total, period, fidelity | N5, the token reader. |
| Shift activity | Entries | N4, the list. |
| Shift activity | Totals | N4, the counts. |
| Shift activity | Tracker link | Identifier text in the summary, with `--plane-url`. |

## 4. States

The prototype has a switch for these states; its `README.md` lists them.

| State | When | What the page shows |
| --- | --- | --- |
| Normal | All sources answer. | As in section 2. The freshness control is grey: "Live, read 2 s ago". |
| Empty | Agents are online and nothing needs the owner, nothing was said, nothing happened. | Each part says so in one grey line, in words that tell what would appear: "Nothing needs you." "Nothing happened in the last 8 hours." "No request is without a reply." No picture, no large empty box. Lines still show their idle agents. |
| Stale | The stream is lost, or the store read fails for more than 10 seconds. | The control is amber: "Not live, last read 14:26". A band under the strip says when the page lost Cairn and that everything below is as it was then. The owner can still browse: see the rule below. |
| Degraded | One source fails while the store answers: panes, windows, quota or tokens. | The control is amber: "Live in part, 3 sources failed". One quiet band names each failed source and since when. Only the parts that need the failed source change, as the table below says. |
| 100 agents | Exactly 100 unique online sessions in 13 lines. | The same screens. Lines with trouble are on the first screen. A line with more marks than fit one row wraps them to a second row. The census adds up. |
| No agents | No session is online. | The bar is an empty outline and the band says "No agent is online" and when the last one was seen. "Needs you", the lines with their offline counts, the quota and the shift activity stay. |

### The stale rule

- **Browsing stays possible.** Every screen, fold and detail that the page
  already holds can be opened. Each carries "as of 14:26". Text keeps its
  contrast; the page is not faded to show that it is old.
- **Actions with an effect are off.** Send, acknowledge, cancel and reply
  are disabled. Each says why in words, beside the control, and keeps a
  readable label.
- **A read on demand** (a message body) is tried and says "not readable
  now" when it fails.
- **Coming back.** The page tries again by itself, first after 1 second,
  then at twice the time up to 30 seconds. Each new stream has a new epoch.
  The actions turn on only after the first fresh snapshot of the new epoch
  for the scope of the screen. A stream that connects and sends only host
  data does not turn them on. The server checks every action again,
  whatever the page believed.
- The page returns to normal without a reload, and keeps focus, the chosen
  row and the scroll position.

### Five sources that fail apart

Each source has its own last good reading, its own age and its own status.
A status is one of a few fixed words: live, old, not readable, not set up.
The page never shows the error text of a collector.

Three times are kept apart. The **age of a value** is when its provider
measured it: the usage service, the transcript. The **age of a read** is
when the server last read the source with success. The **delay to the
page** is when the browser got it. A value is not old because nothing
changed: a quota reading of four minutes ago from a service that reads
every five minutes is fresh. A source is "old" when its read misses the
deadline below.

| Source | Normal delay | Called old or failed after | What changes | What stays |
| --- | --- | --- | --- | --- |
| Store | 5 s | 10 s without a read | The state "Stale" above. | Browsing. |
| Panes (Herdr) | 10 s | 30 s | An agent is "busy" or "idle" as it reported itself; the words say "busy", not "working". "Needs you" and "finished" cannot be told from idle: the bar has three parts and the plant says so in one sentence. Rows "Your turn" may be missing, and "Needs you" says so. The pane of an agent reads "not readable". | Everything from the store, with its actions. Context room, quota, tokens. |
| Windows (transcript reader) | 60 s | 5 min | Each fill keeps its own measured age and is marked "reader failed since 14:30". The freshness control, Plant, Line, Station and Capacity all name the failure. A fill with no reading is "not known" with the reason, and is counted as such, never as fine. | The store, panes, quota, tokens. |
| One reader for one agent | - | - | That agent only: "not known", with the reason. | Every other agent. |
| Quota (usage service) | 5 min | The service's own `stale_after_seconds`, or two missed reads | No bar. The last reading in words with its age, or "not readable since 14:10". | The token total. Everything else. |
| Tokens (token service) | 5 min | 15 min | "Tokens: not readable since 14:10". | The quota rows. Everything else. |
| A source of "Needs you" | 5 s | 10 s | One fixed line names the source that could not be read (as today). | The rows of the other sources. |

The deadlines are proposals for the implementation, not measurements.

Rules for attention:

- Two signal colours and no more. Amber is a call: the owner can advance
  something, or a quota is under 15% left. Red is a stop: something no
  longer moves, or a context window is at 90% or more by a measurement of
  the last 24 hours. Nothing that is normal has a colour; "working" is
  black, not green.
- A colour never stands alone. A state has its shape and its word, a part
  of the bar has its pattern and its number, a row has its type in words.
- A share with a limit is drawn with its number, the word "used" or "left",
  and a mark at the limit. The same words are on Plant, Line, Station and
  Capacity: "92% used", never a bare "92%".
- No sound, no blinking, no notification from this page. The board calls the
  owner; the page is where the owner looks.
- A row leaves "Needs you" when its cause is gone. The owner never has to
  dismiss a row to make the count right.
- Standing rows are folded and not counted, so that the count means "now".
  A gate of the owner is never standing (the rule is in section 2).
- An old value is never shown as current. It carries its age, or it is
  replaced by "not known". An old value never outranks a fresh one.
- A number that is zero and a number that is not known look different: "0"
  and "?". A source that does not exist yet says "not available".
- A failed source never takes the store's parts with it: with panes,
  windows, quota or tokens down, every row and action that needs only the
  store still works.
- Text has a contrast of at least 4.5 to 1, and the outline of a mark, a
  bar, a control and the focus ring at least 3 to 1, in the light and in
  the dark theme. This holds for amber and for red too.
- An update keeps focus, the chosen row, the chosen filter and shift, and
  the scroll position. A control that is drawn again keeps its identity.

## 5. Operator actions

Every action is a button or a link. None shows a command. A control is
offered only when its target is eligible now. Seeing an agent on the page
gives no permission to act on it. The server decides each time.

Every action that writes carries a `request_id`. A retry with the same ID
and the same fields returns the result of the first try and has one effect.
The same ID with other fields is refused (`IDEMPOTENCY_CONFLICT`). A
conflict leaves the target as it was; the page shows the present state and
asks again. No action breaks a lease: where an agent's turn holds the
delivery, the page says so.

### Exists for campaign members today

| Action | Where | The target must be | Operation | Conflict and retry |
| --- | --- | --- | --- | --- |
| Open an agent, a line, a row | Everywhere | Any. | Navigation. | None. |
| Read a message | Needs you, messages | An event in the log of the line it is opened from, or one with a pending or leased delivery to the owner that this page owns. | `GET /api/swarm/event`. The body is read only then, at most 16 KiB. | Outside that scope the answer is the same "not found" as for an unknown event. |
| Acknowledge one delivery to me | Needs you, rows "Sent to you" | The oldest eligible delivery to the owner in the collection, on its owner page. Every other row says "not next: 2 earlier ones first" and links to the oldest. | `action/acknowledge` with the delivery that the page expects. One delivery at a time, in order. | When the head has changed the server answers with a conflict and the new head; nothing is acknowledged. A delivery under a live manual lease is refused, and the row says that a session holds it. A closed campaign cannot acknowledge. |
| Write to an agent | Station; Needs you (decision, stalled, handoff) | The current root, an active member or a role address of an active campaign. | `action/send`: a request or a notice, delivered at the agent's next turn. The page shows it as sent and not yet seen until the agent takes it. | A target that is no longer eligible is refused with the reason, and nothing is sent. |
| Replace my earlier notice | Station, in the form "Write" | A notice from the owner to the same recipient, where every notice that it replaces belongs to a campaign event. Only the owner's own notices. | `action/send` with `supersedes`. | Else the whole send is refused with a fixed message. |
| Cancel one delivery | Station, queue | A delivery of a campaign event, or one that is live for an active member. | `action/cancel-preview`, then `action/cancel-delivery` with a reason and the token of the preview. The preview is for one recipient: it names the recipient, the other deliveries of the same event as context, the state of the group, the reply count, and whether this delivery's reply counts. Exactly one delivery changes. | When those facts change before the confirmation, the server answers with a conflict and a fresh preview, and the owner confirms again. The outcome is "cancelled", "cancel pending" while a turn still holds the delivery, or "already ended". |
| Cancel a registered wait | Station, registered waits | A wait in the state waiting whose owner is in the campaign. | `action/cancel-wait` with the wait and the owner that the page shows (`expected_owner`). | When the owner of the wait has changed, the server answers with a conflict and the wait; nothing is cancelled. |

Links out are not actions of Cairn. A link is made only to a destination
that the server's configuration names: the tracker (`--plane-url`), the
board (a proposed flag `--board-url`), the usage page of the host. The
configuration holds addresses, no credentials. A link carries no token and
no text of the page, and it sends no referrer. Without a configured board
the row says "Answer on the board at home". The trust is as today: the
services on the host's name are trusted together, and this design changes
no login.

### Proposed for agents in no campaign (owner decision)

Today a send and a cancellation need a campaign, and 57 of 63 online
sessions are in none (digest). Until owner decision 3 these controls are
shown as "Not available: needs a decision of the owner", and the server
refuses the operation.

| Action | The target would have to be | Operation | Conflict and retry |
| --- | --- | --- | --- |
| Write to an agent in no campaign (CAIRN-902) | An online session of the collection, at its current execution, that is not stopped. | The same `action/send`, on the same delivery path, with a wider rule for who may be addressed. | As for a member. A session that stopped meanwhile is refused. |
| Cancel one delivery of such an agent (CAIRN-902) | A pending or leased delivery to that session. | The same preview for one recipient, then the same cancellation. | As for a member. |
| Cancel a registered wait of such an agent | A waiting wait owned by that session. | The same `action/cancel-wait` with `expected_owner`. | As for a member. |
| Reply to a request (CAIRN-867, open) | A request that is addressed to the owner and still open. This is new for members too. | A response that names the request as its cause: a causal reply. It closes the owner's part of the request and counts in its fan-in. An acknowledgement does neither: it only takes the delivery out of the owner's inbox. | One reply for each request. A request that was cancelled, expired or closed meanwhile is refused, and the page shows its present state. A retry gives one response. |

### Deferred and cut

- **Deferred: acknowledge many deliveries at once** (CAIRN-873). The page
  uses the single acknowledgement, in order. A bulk action would need a
  cutoff, a preview, rules for live leases, partial outcomes and a safe
  retry. It is outside this plan and outside acceptance.
- **Cut: bring a pane to the front in Herdr.** A click in a browser, maybe
  on a phone, would move the focus on the host's desktop. Decision 0022
  says that the view does not focus a session, and that stays. The page
  names the pane as Herdr does.

Not offered, and why: starting, stopping or compacting an agent (Herdr and the
harness do that); moving a tracker item (Plane does that); answering a board
question on the page (the board has its own rules for lifetime and default);
any action on more than one delivery at once (each delivery has its own
recovery).

## 6. Privacy, performance, deletions

### Fields that may leave the server

Each route has a list of fields. The server builds its answer from that
list before it writes JSON, for a request and for the stream alike. A field
that is not on the list of a route is not read into its answer.

| Screen and read | Fields that may leave the server | Never on this route |
| --- | --- | --- |
| Plant (N1, and its stream) | Census numbers and coverage. Line ID, name, kind. For a session: label, state, line. Queue counts and ages. Context: label, percent used, time measured. Status words of the sources. For the four rows: key, type, title, line, labels, age, number waiting. For the open requests: the two labels and the age. For the preview: the fields of Shift activity. | Task text, prompt line, pane title, message body, the summary of a request. |
| Needs you (N2) | Row key, type, gate, title, line, labels of the subject and of the agents that wait, ages, coverage, the fixed sentences of the type, the summary of a ledger item. | Prompt line, pane title, message body, the text of a board card. |
| Line (E2, E5, N9) | The fields of Plant for this line. Role label. "Works on" with its source, which may be the first line of a prompt. Custody, queue, open requests with their one-line summary, fan-in counts and labels, registered waits. Assignment counts. Gate summaries. Message envelopes: sender, recipient, kind, one-line summary. | Pane title, message body. |
| Station (N3, N8) | The fields of Line for this agent. Harness, model, subscription name, pane name, the terminal title of the pane, time online, helper conversations by label and state. | Message body. |
| Capacity (E3, N5, N7) | Labels, line, percent used, time measured, compactions, state. Counts of the bands. Subscription names, window names, percents, reset times, ages, status words. The token total with unit, period and fidelity. | Any text from the store other than names. |
| Shift activity (N4) | Time, type, line, label, the one-line summary of the event or of the ledger item, the tracker identifier, the counts. After owner decision 2: project, short hash, first line of the commit. | Prompt line, task text, pane title, message body. |
| Message detail (E4) | One body, at most 16 KiB, with its envelope. | Anything outside the scope of the screen that opened it. |

A text field is allowed by its source, and each is cut to a fixed length:
the summary of an event, the summary of a ledger item, the task text that
an agent reported, the description of a campaign, the first line of a
prompt that the owner typed. The page does not promise to find a secret
inside such a text. It promises that no other text is sent.

Never on any route: transcript text; tool output; tokens and addresses that
carry a token; the text of a board card; anything from a private Council
session; the raw message of a failed collector. A private Council session
is left out where the data is read, before any field is taken.

### Rules for the page

- **DOM, title, ARIA.** A field that is not on the list of a screen is not
  in its text, not in a `title`, not in an accessible name or description
  and not in a data attribute. The picture of the marks is described by its
  counts only.
- **Prompt line.** The first line of a prompt that the owner typed is shown
  on Line and Station as "works on", marked "first line of your prompt".
  The owner approved this on 2026-11-29 for this purpose. It is not on
  Plant, not on Capacity and not in the shift activity, and never more than
  the first line.
- **Message body.** It is read only when the owner opens that message, in
  the scope of the screen that shows it, at most 16 KiB. The page drops it
  when the detail closes, when the owner signs out and when the session is
  lost. An answer that arrives after the detail closed is thrown away. An
  event ID that the owner saw on another screen gives no wider right: the
  server checks the scope at each open. Shift activity covers the whole
  collection and offers "Read" only where that rule allows it.
- **Text is text.** Text from the store is put on the page as text, never
  as markup. The only links made from text are tracker identifiers that
  match the tracker's pattern.
- **Links.** Only to the destinations of section 5. No link carries a token.
  The sign-in link that `cairn swarm url` prints is never on the page.
- **Address, title, storage.** An address, the page title and the browser's
  storage hold no text from the store. Storage holds choices of the owner
  only: the shift, an open fold, the theme. The place on a screen is kept
  for the visit, not across sign-ins.
- **Logs.** The server log holds the route, the status, the time taken and
  fixed codes. It holds no summary, no prompt line and no body. The
  diagnostic of a failed read stays in the server log; the browser gets a
  fixed status word.
- **No other host.** The page loads nothing from another host: no font,
  script, style or image. The server sends `Content-Security-Policy:
  default-src 'self'`, `Referrer-Policy: no-referrer` and `Cache-Control:
  no-store`.
- **Doors.** They do not change: loopback with the token, and the tailnet
  address for the owner's login and devices.
- **Reads of the host.** N5 reads only the targets that the configuration
  names, on loopback, with a limit on the size and the time of each answer.
  A failed read touches no other source. A browser that only looks causes
  no write and no record in the store.
- **Screenshots and fixtures.** A screenshot of the live page holds private
  text. It is never committed and never published. Tests, the prototype and
  its failure messages use invented data. The tests put marked invented
  strings into every field that must not leave the server, and look for
  them in every answer and on every screen.

### Performance budget

How the reads run:

- **Shared by scope.** A scope is the plant, one line, one agent, capacity,
  or one shift. One read loop runs for a scope while at least one browser
  shows it. Every browser on that scope gets the same answer.
- **Only on demand.** With no browser on a scope its loop does not run. The
  readers of panes, windows, quota and tokens run only while a screen that
  shows them is open.
- **For each client:** its own cursor in the log, its own sign-in and its
  own bounded send queue. A client that is too slow is dropped and
  reconnects; it does not grow a buffer on the server.
- **Bounded across scopes.** At most eight scope loops run at once. A ninth
  waits its turn, and its screen says "waiting for the first read".
- **Clean end.** When the last client of a scope leaves, or its connection
  is found lost, the running query is cancelled and the loop stops within 5
  seconds. A lost connection is found within 30 seconds. An expired sign-in
  closes its stream.
- **Reconnect.** A client that returns continues after its cursor when the
  gap is at most 300 events. Else it gets a new window and a snapshot. A
  reconnect starts no second loop.

The ceilings below are proposals. Nothing in this table was measured on
the prototype. They are checked on a seeded store with a backlog like the
live one: 100 online sessions in 13 lines, 2,000 open deliveries, 4,400
handled deliveries, 500 ledger items and a log window of 300 events (the
live store holds 4,370 handled rows and 73 ledger items; digest).

| Case | Reads of the store in a minute | Database CPU in a minute | Traffic in a minute |
| --- | --- | --- | --- |
| No tab | 0, and no read of panes, windows, quota or tokens | 0 CPU-seconds from the page | 0 bytes |
| One tab on Plant | At most 12 | At most 3 CPU-seconds, which is 5% of one core | At most 250 KB at the first load, then at most 200 KB |
| Five tabs on Plant (same scope) | At most 12, as for one tab | At most 3 CPU-seconds | At most 200 KB for each tab |
| Five tabs on five scopes (Plant, two lines, one agent, Capacity) | At most 12 for each scope | At most 6 CPU-seconds in all | At most 200 KB for each tab |
| Five tabs, mixed (three on Plant, two on one line) | At most 12 for each of the two scopes | At most 4 CPU-seconds in all | At most 200 KB for each tab |
| Five reconnects in a minute, one tab | No more than for one tab | No more than for one tab | At most one snapshot and 300 events for each reconnect |
| Quota and tokens | At most one read of each service in 5 minutes | None in the database | At most 256 KB and 2 seconds for each answer |

Traffic counts everything that the server sends to a tab: snapshots, log
events, host data and keep-alive lines. Where a bounded read of the token
service is not possible, the page shows the link and "not available", not
a slow read.

**The test that can fail.** A server test runs each case for three minutes
after one minute of warm-up, on the seeded store. For each minute it reads
the number of queries and their CPU time from the database's own counters,
and the bytes sent to each client from the server. The worst minute counts.
The test fails when a ceiling is passed. A second test closes every client
and fails when a query of the page runs more than 5 seconds later. A third
test reconnects five times and fails when a second loop starts, or when an
action is accepted before the first fresh snapshot of the new stream.

| Measure | Today | Budget |
| --- | --- | --- |
| Plant read (N1), server time, on the live store | Median 764 ms for the landing read (digest, 12 reads); 1.17 s in the lead's one read | 250 ms at the 95th percentile with 100 online sessions and the seeded backlog. The digest measured the two slow queries at 1,002 ms and at 40 ms after one change (CAIRN-874). |
| Line read (E2) | 80 to 180 ms (lead's reads of the live page) | 150 ms at the 95th percentile. |
| Database time of one open page | 19 CPU-seconds of the database in 65 s, and 2.55 MB sent (digest) | The table of cases above. |
| Time until a change is on the page | 2 s (campaign stream), 5 s (landing) | 5 s for the store, 10 s for pane state, 5 minutes for quota and for tokens. |
| Plant snapshot | Not measured | At most 60 KB for 100 agents before compression. Sent only when it changed. |
| First screen complete | Not measured | 1 s on loopback, 2.5 s on a phone over the tailnet. |
| Height of Plant with 100 agents | 3,601 px at 1280 px with 63 sessions online, 56 of them on that page (lead's look) | 2,000 px at 1280 px and 2,500 px at 390 px: two and a half and three screens. |
| Height of Line with 12 agents | 3,167 px with 7 members (lead's look) | 1,400 px at 1280 px. |
| Elements on Plant with 100 agents | Not measured | 1,500. |
| Scripts and styles | 3,160 lines | 150 KB, no framework, no build step, no web font. |
| Redraw | An unchanged answer is not drawn again | The same, by row: focus, a fold, a chosen row and the scroll position stay through an update. |

What the prototype measures for these budgets is in
[`checks.md`](swarm-factory-ui-prototype/checks.md). The prototype can show
layout and size. It cannot show server time, database time or traffic.

### What to delete from the present page

1. The five figures that count only the sessions outside campaigns.
2. The landing page and the campaign page as two pages with two sets of
   rules. Members of a campaign are part of the plant.
3. The copy control and the fold for the focus command of a pane, and the
   fold with the command line that resolves a row.
4. The four ages in the header of a campaign page. One freshness control
   with its list replaces them.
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

Each criterion has a number that does not change. A criterion that was
changed in version 2 keeps its number. New ones follow AC-44. "The seed" is
a fixture with exactly 100 unique online sessions in 13 lines, three of
them campaigns, with the rows and states of the prototype, and with one
session that is a member of two campaigns.

The criteria are in two lists. The first list can be shown now on the offline
prototype, with invented data; its checks and results are in
[`checks.md`](swarm-factory-ui-prototype/checks.md). The implementation
repeats them on a seeded store. The second list needs the later
implementation: a server, a store and real effects. Nothing in the second list
is claimed today.

### What the offline prototype can show now

Plant

- **AC-01** With the seed at 1280 by 800 px, without scrolling, the page
  shows: the number of agents online; five numbers by state whose sum is that
  number; at least eight lines.
- **AC-02** The census adds up: the sum of the lines and the sum of the
  states each equal the number of agents online. A session in two campaigns
  is counted once, in the newer one, and is named "also in" on the other.
  (The sums by context band and by subscription are AC-21 and AC-54.)
- **AC-03** At 390 by 844 px, without scrolling, the page shows the bar of
  states with its numbers and at least two lines; the page does not scroll
  sideways at any screen.
- **AC-04** With the seed the page is at most 2,000 px tall at 1280 px and
  2,500 px at 390 px.
- **AC-05** Lines are in this order: lines with an agent that needs the owner
  or is stalled, or (once the Needs-you part is in place) with a current row
  in "Needs you"; then by agents working; then by size.
- **AC-34** With five lines in the seed whose agents are all idle, those lines
  take no row each: they are in one block "Idle lines", and each still shows
  one mark for each agent.
- **AC-35** With six current rows of one type and one cause (six deliveries
  that failed with the same code in the last 24 hours), Plant shows them as
  one row with the number six, and the screen "Needs you" unfolds all six.
  Six rows about stopped agents that nobody waits on are standing: they are
  in the fold on both screens.
- **AC-36** An open decision or question for the owner is above every other
  row. Among the other rows, a row with two agents waiting is above a row
  with one; with equal numbers, a question is above a stalled agent; with
  equal numbers and group, the newer row is first.
- **AC-06** Each state has a mark of its own shape. The marks of a line are
  one picture with one sentence that gives the count of each state; a test
  reads the states from that sentence, not from a colour. No mark is a link,
  has hover text or takes keyboard focus.
- **AC-45** Every line has an ID of the form `campaign:NAME` or
  `project:NAME`, or `no-project`, and its address uses it. With helper
  conversations in the seed the plant shows the sentence "N helper
  conversations are counted as agents".
- **AC-46** With the Needs-you part in place, the first screen of Plant
  shows at 1280 by 800 px the count of "Needs you" and four rows, the first
  of which starts above 600 px, and at 390 by 844 px the figures, two rows
  and a link that says how many current rows are not shown.

Needs you

- **AC-07** No row on any screen contains a command line, and no control
  copies one. A test fails when the text of the page matches a shell command
  of the present page (`herdr agent focus`, `cairn `).
- **AC-08** No title contains a UUID.
- **AC-09** A row has exactly one main action, and the name of the action
  starts with a verb.
- **AC-10** An open decision or question for the owner is in the count of
  the top strip and in the list, also when it is older than 24 hours and no
  agent waits. Every other row that is older than 24 hours with no online
  agent waiting, and a row about a stopped agent with no agent waiting, is
  not in the count, has no colour, and is in one fold with its number, the
  same on every screen.
- **AC-47** With twelve other current rows in the seed, an open decision
  for the owner that is three days old is among the four rows of Plant and
  in the first screen of "Needs you" at both widths.
- **AC-48** "Waiting" counts distinct online agents: an agent with two
  requests to one subject counts once. A row with no request and no
  registered wait shows no number. The standing fold opens into its rows,
  and each opens its own detail. With pane state not readable the screen
  says that rows "Your turn" may be missing.
- **AC-49** A row chosen on Plant or on "Needs you" opens the detail of
  that row. At 390 px the sheet is a dialog: focus moves in and stays in,
  nothing behind it takes focus, and Escape and "Close" return focus to the
  row. The age of the oldest row is a link to that row.

Line and Station

- **AC-13** A line screen with 12 online agents shows all 12 by 1,100 px at
  1280 px.
- **AC-14** Members that are not online take one folded line.
- **AC-15** The line of words for the assignments gives, for each status,
  the number of assignments of the ledger with that status. The screen has
  no boxes for it.
- **AC-16** "Works on" names its source. For an agent with task text, a prompt
  line and a held request, the task text is shown.
- **AC-17** `/agent/agent-N` shows the same parts for an agent in a campaign
  and for an agent in none.
- **AC-18** An agent whose context room is not known shows "not known" and a
  reason, and is in the count "not known" of Capacity.
- **AC-43** An agent that sent a request to another agent and has no reply
  that names the request is shown with "no reply yet from" that agent and
  the age, with no registered wait in the store. The page does not call it
  blocked or stalled.
- **AC-50** At 390 by 844 px the first screen of a line shows at least one
  agent that works now, with its task.
- **AC-51** A request to three agents with two causal replies reads "2 of 3
  replied" and names the third. A recipient that completed its delivery
  without a reply still counts as not replied. A cancelled delivery, a
  closed group and a read that misses a recipient are each said in words.
- **AC-52** Custody, queue age, a request with no reply, and a registered
  wait are four separate texts on a row. Hold age alone gives no red.

Capacity and shift activity

- **AC-19** With a quota reading older than its `stale_after_seconds`, the bar
  is not drawn and the row shows the age of the reading.
- **AC-20** A window with 12% left is amber; a window with 16% left is not.
  Each number carries the word "used" or "left".
- **AC-21** The counts of the four bands, plus "historic", plus "not known",
  equal the number of agents online.
- **AC-22** Each total of Shift activity comes from its own count. With more
  entries in the period than the list holds, the total is larger than the
  number of rows and the list says so. A type with no source reads "not
  available", not 0.
- **AC-53** At 1280 by 800 px and at 390 by 844 px the first screen of
  Capacity shows each agent with a fresh context risk (up to five) by label,
  with "N% used" and the age of the measurement. A measurement older than 24
  hours is not there.
- **AC-54** A quota row says what is used and what is left in words, the
  window, the time of reset and the age of the reading. A window that the
  service does not name is shown with its number and has no tick for time
  passed. The agents by subscription and "subscription not known" add up
  to the census.
- **AC-55** The token total names its unit, its scope, its period with UTC
  boundaries, its fidelity and its own age. No screen has the word "cost"
  for quota or tokens, or a price. With the quota reading failed the token
  total is still shown, and the other way round.
- **AC-56** Before owner decision 2 no screen has an entry or a count
  "landed" other than "not available". Entries of the type "decided" are
  shown. The period shows its start and its end.

States, privacy, access

- **AC-23** When the stream is cut, within 15 s the control reads "Not
  live" with the time of the last read, every action with an effect is
  disabled and says why, and no figure changed. Screens, folds and details
  that the page holds still open. When the stream returns, the page is live
  again without a reload, and the actions stay off until the first fresh
  snapshot.
- **AC-24** With the pane read failing, no agent is shown as "needs you" or
  "finished", the plant names the failed source, and what comes from the
  store still updates.
- **AC-25** With no online session the page says so and shows no bar segments,
  and the parts that need no online agent ("Needs you", the shift activity,
  where built) are still there.
- **AC-26** The page makes no request to another host. A test loads every
  screen with the network closed except for the server.
- **AC-27** A summary that holds markup is shown as text.
- **AC-28** No address and no key of the browser's storage holds a summary, a
  task text or a prompt line.
- **AC-32** Every control can be reached and used with the keyboard and has a
  visible focus that the bottom bar never covers. A control is at least 24
  by 24 px; a button and the freshness control at 390 px are at least 44 px
  high. Nothing that cannot be used takes a keyboard stop.
- **AC-37** No screen scrolls sideways at 390 by 844 px or at 320 by 568 px,
  and no part inside a screen is wider than the screen, except a pane that
  is made to scroll.
- **AC-38** In the light and in the dark theme, text has a contrast of at
  least 4.5 to 1 and the outline of each mark, bar and control and the focus
  ring at least 3 to 1. This holds for amber and red, and for the label of a
  disabled action.
- **AC-39** With colour removed from the page (a grey filter), the five
  states, the parts of the bar of states and the two kinds of row type can
  still be told apart.
- **AC-40** While nothing changes in the store, no live region of the page
  changes.
- **AC-41** An agent at 92% by a measurement that is three days old has no red
  and is not in the count of agents low on context room; the same agent with a
  measurement of ten minutes ago is. In the figure of a line the old 92%
  never stands before a fresh 91%.
- **AC-42** A share with a limit (context room at 90% used, quota at 15%
  left) is drawn with its number, the word "used" or "left" and a mark at
  that limit, and a screen reader gets the same number and word.
- **AC-44** No state that is normal is drawn in a colour other than black or
  grey.
- **AC-57** Each screen has one main heading and a heading for each part.
  The top strip has one link to Plant.
- **AC-58** An update of the page keeps keyboard focus, the chosen row, the
  chosen filter and shift, and the scroll position. Escape closes the list
  of sources and returns focus.
- **AC-59** Each action control opens its own preview with invented data,
  or its own state "Not available: needs a decision of the owner". No two
  different actions end in the same message.
- **AC-60** Marked invented strings are put into the prompt line, the pane
  title, a message body, a board card, a private Council session and a
  collector error of the prototype's data. None is in the text, a `title`,
  an accessible name or a link of Plant, Capacity or Shift activity. The
  prompt line is on Line and Station only; the pane title on Station only.
- **AC-61** With one source failed at 390 px, the band is one line and at
  least two lines of the plant are on the first screen. With windows failed,
  panes, quota and tokens are still live, and each source has its own age in
  the list of the freshness control.

### What needs the later implementation

Reads and counts on a store

- **AC-11** A ledger item whose status is settled, or whose kind is not
  decision or blocker, makes no row.
- **AC-12** When the cause of a row is gone in the store, the row is gone at
  the next update, with no action of the owner.
- **AC-62** On a seeded store the census counts each online session once,
  by the rule of section 1, and the sums of the parts that are built hold
  on every read. With CAIRN-906 open, helper conversations are counted and
  named as such.
- **AC-63** Shift activity on a seeded store: a completed assignment that
  was edited later has one entry, at the time of its completion; an item
  with no linked event has no entry and the list says "not available"
  before the cutover; the same event read twice gives one entry; the totals
  of 8 hours, 24 hours and 7 days each equal a direct count of their source.
- **AC-64** A value keeps the age of its provider. A quota reading whose
  window has reset is shown as historic. A reader that fails is named
  within its deadline on Plant, Line, Station and Capacity.

Privacy

- **AC-29** The body of a message is not in any answer of the server until the
  owner opens that message.
- **AC-65** For each route and its stream, the answer holds only the fields
  of that route's list. A test puts a marked string into every other field
  of the seeded store, also into a private Council session and a board
  card, and finds none in any answer, on any screen or in the server log.
- **AC-66** A body is served only in the scope of the screen that opens it;
  an event ID from Shift activity outside that scope gets "not found". After
  the detail closes, after sign-out and after a lost session the page holds
  no body, and a late answer is thrown away.
- **AC-67** Every link out goes to a configured destination, carries no
  token and sends no referrer. A failed source shows a fixed status word,
  never the text of the error.

Actions: real effect, conflict and retry

- **AC-68** Acknowledge. On the oldest eligible delivery it completes that
  one delivery and its row leaves. On any other row the control is off and
  says which is next. When the head changed, the server answers with a
  conflict, nothing is acknowledged, and the page shows the new head. A
  delivery under a live lease is refused in words. A retry with the same ID
  completes once.
- **AC-69** Write, for a campaign member. One event is committed, and the
  row reads "sent, not yet seen" until the agent takes it. A target that is
  not eligible is refused with the reason and nothing is sent. "Replace" is
  refused where a replaced notice is outside a campaign event. A retry
  with the same ID gives one event.
- **AC-70** Cancel one delivery. The preview names one recipient and what
  happens to the group. The confirmation changes exactly one delivery; the
  others keep their state. When the facts changed, the server answers with
  a conflict and a fresh preview. "Cancel pending" is shown while a turn
  holds the delivery. A retry reads back the committed outcome.
- **AC-71** Cancel a registered wait. It is sent with the owner that the
  page shows. When the owner changed, nothing is cancelled and the page
  shows the wait as it is now. A retry reads back the result.
- **AC-72** Before owner decision 3, for an agent in no campaign: each of
  the four proposed controls reads "Not available: needs a decision of the
  owner", and the server refuses the operation.
- **AC-73** After owner decision 3: write, cancel one delivery and cancel a
  wait pass AC-69 to AC-71 for an agent in no campaign. A reply publishes
  one response that names the request as its cause; the request leaves
  "Needs you"; its fan-in count rises by one; an acknowledgement alone does
  none of this. A reply to a request that closed meanwhile is refused. A
  retry gives one response.

Cost, reconnect, compatibility

- **AC-30** On the seed, 95 of 100 plant reads take at most 250 ms of server
  time.
- **AC-31** With no browser connected the server reads neither the store, nor
  Herdr, nor the transcripts, nor quota, nor tokens.
- **AC-74** The cases of the table in section 6 (no tab, one tab, five tabs
  on the same, on distinct and on mixed scopes) stay under their ceilings
  for reads, database CPU and traffic, in the worst of three minutes.
- **AC-75** Within 5 seconds after the last client leaves, no query of the
  page runs. Five reconnects start no second loop. An action sent before the
  first fresh snapshot of a new stream is refused by the server.
- **AC-76** The present addresses (`/?campaign=NAME`) lead to the line
  screen. Until slice 7 the present page stays reachable at an address of
  its own, and both pass AC-26 to AC-29.
- **AC-77** After owner decision 2: one notice for each push that
  succeeded; a failed or repeated push gives no second entry; the notice
  wakes no agent and is in no prompt and no recall; a browser that only
  looks writes no record.
- **AC-33** Before a slice is reported done, its first screen has been looked
  at on the owner's live data at 1280 px and at 390 px, and its height is
  written in the work item.

## 8. Slices

Each slice is one Plane item under CAIRN-826. After each slice the owner
has something that works by itself, and every slice before it still holds.
The guards come with the first screen that needs them, not at the end: the
list of fields for the route, the freshness control with the stale rule,
the access rules, and the present page kept reachable. Each slice passes
AC-33, and, for the screens that it adds, AC-07, AC-08, AC-23, AC-26 to
AC-28, AC-32, AC-37 to AC-40, AC-44, AC-57, AC-58, AC-60, AC-65 and AC-67.
A criterion is given to the first slice that can pass it; no slice is
measured by a part that a later slice builds.

| # | Title | What the owner gets | What to build | Acceptance of its own | Depends on |
| --- | --- | --- | --- | --- | --- |
| 1 | Plant: one true census on one screen | The whole plant on one screen: every agent counted once, by line and by state, with a count that adds up or says what it misses. | The read N1, shared by scope and on demand, with its stream. The census with stable line IDs and the sentence about helper conversations. The top strip with the freshness control, the stale rule and the sources store and panes. The lines with their marks and the block of idle lines. The figures for parts that do not exist yet are not shown. The present page stays at an address of its own. Folds in CAIRN-874. | AC-01 to AC-06, AC-23 to AC-25, AC-30, AC-31, AC-34, AC-45, AC-62, AC-74 to AC-76 | CAIRN-874. CAIRN-906 for a complete count; without it the count says so. |
| 2 | Needs you: one list, gates first | What the owner can advance, in one list, with the gates always in sight and old rows folded. Read a message and acknowledge the next delivery. | The reads N2 and N9. Gates, current and standing rows, grouping by cause, agents that wait. The screen with its groups, the detail and the phone dialog. The four rows and the figure on Plant. Titles that a person can read (CAIRN-894). Message detail with its scope and its disposal. The single acknowledgement. | AC-09 to AC-12, AC-29, AC-35, AC-36, AC-46 to AC-49, AC-66, AC-68 | 1. |
| 3 | Line: assignments, gates and agents | Who works on what in a line, and who has no reply yet. | The line screen for a campaign, a project and "no project". The line of words for the assignments, the gates, the agent rows, open requests with fan-in (N9), registered waits, the fold for offline members (CAIRN-893). The present campaign addresses lead here. | AC-13 to AC-16, AC-43, AC-50 to AC-52 | 1. |
| 4 | Station: one screen for one agent | Everything about one agent, in a campaign or not, and the actions that exist today for a campaign member. | The read N3 and the screen (CAIRN-902 for the detail of an agent in no campaign). "Works on" with its source (CAIRN-869, CAIRN-892, CAIRN-905, CAIRN-907). The pane by its Herdr names (N8). Write, replace, cancel one delivery with its preview, cancel a wait, for campaign members. For other agents the controls read "not available". | AC-16 to AC-18, AC-59, AC-69 to AC-72 | 1. |
| 5 | Capacity: context room | Who is low on context room, by name, and how the rest of the plant stands. | The windows source in the freshness control. Context at risk, the bands, historic and not known (CAIRN-866). The figure "Capacity" on Plant, where quota reads "not available". | AC-18, AC-21, AC-41, AC-42, AC-53, AC-61, AC-64 | 1. |
| 6 | Shift activity: what happened | What was completed, decided, answered and started in a shift, with honest gaps. | The read N4 with its sources, identities and counts. The screen. The figure and the three entries on Plant. "Not available" for landed, and for every type before the day its source starts. | AC-22, AC-56, AC-63 | 1. |
| 7 | Remove the present page | One page instead of two. | Delete the parts listed in section 6. Update `docs/swarm-view.md` and the browser fixture. Run every criterion of slices 1 to 6 once more on all screens together. | The shared criteria on every screen together; AC-76 ends with this slice | 1 to 6. |
| 8 | Quota and tokens on Capacity | What quota is left, for which agents, and how many tokens were used. | The read N5 with two readers, each with its age and status. The quota rows and the token total, with a link to the usage page. The map of N7 and the row "subscription not known". The quota part of the figure "Capacity". | AC-19, AC-20, AC-54, AC-55 | 5; owner decision 1. |
| 9 | Landing evidence in Shift activity | What landed on trunk. | The landing tool publishes one notice after each push that succeeded (work outside this repository). Entries and a total of type landed. | AC-77 | 6; owner decision 2. |
| 10 | Write, cancel and reply for agents in no campaign | The same actions for every agent, and a reply to a request. | Send, cancel a delivery and cancel a wait for an agent in no campaign (CAIRN-902); reply to a request (CAIRN-867). | AC-73 | 2 and 4; owner decision 3. |

Slices 2 to 6 do not depend on each other. Slices 8 to 10 are built only
after their decision. Not a slice: acknowledging many deliveries at once
(CAIRN-873, deferred) and bringing a pane to the front in Herdr (cut).

### Slices and tracker items

No tracker item was made or changed in this repair. "Existing" means that
version 1 of this document or the digest names the item. It was not looked
up again in the tracker, and whether it is a child of CAIRN-826 was not
checked. "Proposed" means that no item is known; the lead decides whether
to make one.

| Slice | Existing items that it covers | Proposed new items |
| --- | --- | --- |
| 1 | CAIRN-826 (parent). CAIRN-874 (the slow read): folded in. CAIRN-906 (helper conversations): needed for a complete count. | Plant census and shared reads. |
| 2 | CAIRN-894 (titles). | Needs you with gates, standing fold and agents that wait. The read N9 (requests and replies). |
| 3 | CAIRN-893 (members that are not online). | Line screen. |
| 4 | CAIRN-902 (detail for an agent in no campaign; the read only). CAIRN-869, CAIRN-892, CAIRN-905, CAIRN-907 ("works on"). | Station screen. Names of panes (N8). |
| 5 | CAIRN-866 (fill not measured). | Capacity: context at risk and bands. |
| 6 | None known. | Shift activity. A journal event for each change of a ledger status. |
| 7 | None known. | Remove the present page. |
| 8 | None known. | Quota and token readers (N5). Map of subscriptions (N7). |
| 9 | None known. | Landing notice from the landing tool. |
| 10 | CAIRN-902 (write and cancel), CAIRN-867 (reply). | None. |
| Deferred | CAIRN-873 (acknowledge many at once). | None. |
| Not mapped | CAIRN-890: the lead names it as existing; neither version 1 nor the digest says what it covers. | None. |

## 9. Decisions for the owner

Three decisions. Each opens one later slice; slices 1 to 7 need none.

1. **May the page read quota and token use from the host's services?** The
   server would read two services of the host on loopback, as it reads
   Herdr: each with its own reader and its own age, storing nothing. Without
   it the page cannot say what quota is left or how many tokens were used.
   It will not name a cost in money either way. Recommended: **yes**, with a
   link to the usage page for the detail. (Slice 8.)
2. **May the landing tool tell Cairn what landed on trunk?** Agents in no
   campaign write no ledger, and they are most of the plant. After a push
   that succeeded, the landing tool would publish one notice. The notice
   wakes nobody and is not recalled into any prompt. Until then the page
   says "landed: not available" and shows what was completed, decided and
   answered. The other way, the server reading local git, is not
   recommended: Cairn would read repositories. Recommended: **yes, from the
   landing tool.** (Slice 9.)
3. **May the owner write to, cancel for, and reply to an agent in no
   campaign from the page?** Today send and cancel need a campaign, and
   there is no reply (CAIRN-902, CAIRN-867). These are operations that Cairn
   has, with a wider rule for who may be addressed. Until then the page
   shows these controls as not available. Recommended: **yes to all three.**
   (Slice 10.)

Deferred or cut in this repair, so that the owner need not decide them now:

- **Acknowledge many old deliveries at once** (CAIRN-873): deferred. The
  page uses the single acknowledgement in order. Old rows with nobody
  waiting are folded and not counted, so the count is right without it.
- **Show an agent's pane in Herdr with one click**: cut. The boundary of
  decision 0022 stays as it is. The page names the pane.
- **The old rows** need no decision: the rule for standing rows folds them.

## 10. What we rejected and why

1. A graph of who talks to whom, and a ranking by chains of waits: at 100
   agents it is a knot, and a chain is a guess. A list of direct pairs,
   oldest first, answers the question.
2. A board of tracker items, and answering a board question on the page:
   Plane is the tracker of record (decision 0022), and the board has its
   own rules.
3. Buttons to start, stop, restart or compact an agent, and "Show in
   Herdr": Cairn does not act, and a click from a phone would move the focus
   on the host. Lost: one click to the pane. The pane is named instead.
4. Showing what is on an agent's screen: private text, and Herdr's job.
5. Prices in dollars, and a graph of tokens by harness or lane: no price is
   known, and the usage page has the graph. The page shows one total and a
   link.
6. One health score for the plant: an invented number that nobody can check.
7. A card with a picture for each agent, and marks that can be clicked: one
   hundred cards are ten screens, and a mark is too small to hit and costs
   a keyboard stop each. Lost: one click from a mark to its agent. The name
   of the line is the link.
8. Sound, blinking or push messages, and a dark "mission control" look with
   many colours: they teach the owner to ignore the page. Colour is kept
   for trouble.
9. A table of hands by model, a dot for each agent's context room, and five
   boxes for the flow of a line. Idle agents by model are not usable
   capacity; named risks and four bands say more than one hundred dots;
   optional ledger states do not measure progress. Lost: idle counts by
   model, the shape of the spread, the ledger at one look.
10. Acknowledging many deliveries at once, setting a row aside for some
    hours, and charts of throughput over time: each delivery has its own
    recovery, and the other two need new stored state. The fold does most of
    the second; the others wait for a need.
