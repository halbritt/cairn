# Swarm view as a factory control room

Status: **version 4, 2026-11-29; reviewed in three rounds; ten blocking
findings were open at the close of the review; see ["Open after
review"](#11-open-after-review).** The owner answered the five
decisions on 2026-11-30 with yes to all; see
[section 9](#9-decisions-for-the-owner). Slice 10 was built on 2026-12-01 in
campaign `cairn-ui-improvements`; see ["Proposed for agents in no
campaign"](#proposed-for-agents-in-no-campaign-owner-decision). Work: CAIRN-826. Campaign:
`swarm-factory-ui`. This is a design. It builds nothing and changes no running
system. Its evidence is the campaign's research digest (Cairn record
`bdc434c6-a040-4443-a5d8-df7e1be44d8a`, version 12) and the lead's own looks
at the live page; where a number comes from the digest the text says so.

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
answer of a test reader that could be scored. In round 2 reviewers looked at
screenshots themselves (a desk check), which is not a blind trial. The glance
test of the review was answered by a model, not by a person. Its result is in
[section 11](#11-open-after-review), and this document claims no reading time
of a person.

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
  1. It is an active member of an active campaign: that campaign. A session in
     two such campaigns is counted in the campaign that was created later
     (`agent_team_campaign.created_at`). With equal times it is counted in the
     campaign whose name sorts first. The other campaign names it as "also in
     this line, counted in NAME" and does not count it. The rule uses no time
     of a membership: a membership row keeps no time of joining, and its
     `updated_at` moves when a role is edited. So an edit of a role never
     moves a session to another line.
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

The census must add up. Two checks of identity are made on every read:

- no session ID is there twice, and no session is in two lines;
- the sum of the lines and the sum of the five states each equal the total.

**When a check of identity fails**, the census is not valid, and the page does
not show it as a number:

- Plant shows no current total and no bar of states. It says "Census not
  valid: the parts do not add up" and names the check that failed. It may show
  the last good total, marked as such with its time ("last good count: 100
  agents at 14:26"), never as the present count.
- Every write that depends on the census is off and says why: write to an
  agent, cancel one delivery, cancel a wait. These name an agent that the
  census could not confirm.
- Browsing stays: lines, agents, rows, details and links open as before.
  Reading a message in its scope and acknowledging the owner's oldest delivery
  stay on, because they name a message and a delivery, not an agent of the
  census. They need what they always need: a healthy store and, for the
  acknowledgement, a valid head of the inbox. A failed store turns the
  acknowledgement off. A session ID that is there twice does not.
- The census is valid again only with a fresh read that passes both checks.

Two more sums are checks of coverage, each of its own source. A failure there
is a failure of that source only. It does not make the census invalid and it
turns off no write:

- the subscriptions that are bound, plus "subscription not known", equal the
  total (the map of N7). A subscription for which the usage service sends no
  reading is still counted;
- the four bands of context room, plus "historic", plus "not known", equal the
  total (the windows reader).

The prototype checks these sums on its own data, also in its state with 100
agents and with a census that is not valid; the results are in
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
| Shift activity | What happened in the shift: what was answered, started and handed over, and what was completed and decided once a dated source exists for them. Landings are not in it until owner decision 2. | Timestamped sources only; see [section 3](#3-element-trace). |
| Shift | A window of time on the activity: the last 8 hours, 24 hours or 7 days. | A choice on the page. Nothing is stored. |

The page speaks to the owner in plain words: "Needs you", not "andon";
"agent", not "station". The factory terms name the parts in this document
and three of them are on the page: plant, line and shift activity.

Five words that the page never mixes:

- **Turn ended**: Herdr reports that the agent ended its turn. The state
  "finished" means this and nothing more. It does not mean that work is
  completed. Where a screen names the state, its key says so once: "finished:
  the agent ended its turn".
- **Decided**: a decision of the ledger became settled.
- **Completed**: an assignment of the ledger has the status completed.
- **Landed**: a commit is on trunk, by evidence from the landing tool, checked
  after the push. The page has no such evidence today.
- **Idle**: the session is online and no other state holds. It is what the
  session and the pane report, not a promise that the agent is free.

A count or an entry of "decided", "completed" or "landed" needs a dated record
of that change ([section 3](#entries-of-shift-activity)). Where a screen shows
activity, it says which of these it covers and which it does not.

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

An address holds a screen name, a line ID or an agent label. It may also hold
the typed key of one chosen row, and two choices of the owner that are fixed
words: the shift (8 hours, 24 hours, 7 days) and the type filter of the
activity. So a reload and the Back button keep the chosen row, the shift and
the filter. An address never holds text from the store. The present addresses
(`/?campaign=NAME`) lead to the line screen of that campaign.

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
   - "Needs you": the number of current rows; how many of them are gates (open
     decisions or questions for the owner); the number of distinct agents that
     wait; the age of the oldest current row, in words. The figure is the link
     to the list. The age is not a second link.
   - "Capacity": two readings, each with a label that names what it measures,
     so that one is not taken for the other. First the agent with the highest
     fresh fill of its context window ("Context of agent-4107: 92% used,
     measured 1 min ago"), with the number of agents at risk and the number
     whose fill is not known. Then, after owner decision 1, the one usage
     measure of Capacity, with the same label as there ("Quota of Team A,
     weekly window: 88% used of the allowance of this window, read 4 min
     ago"). Before that decision the second reading is "Quota: not available".
   - "Shift activity": its period with clock times ("last 8 hours, 06:26 to
     14:26"), and for that period the number of replies and of agents started,
     each from its own count. Completed and decided read "not available" until
     their dated source exists ([section 3](#entries-of-shift-activity)).
     Landed reads "not available" until owner decision 2. "Not available" is
     never drawn as 0.
2. **Needs you**, at most four rows at 1280 px, in the order of the screen
   "Needs you". The order is fixed for the whole list before the list is cut
   to four. Each row: type, title, line and agent, age, number waiting, one
   action. The owner's gates come first: with four or more open gates all four
   rows are gates, and an ordinary row is never above a gate. The row of a
   gate shows its real handoff as words that can be seen without opening the
   row: "Answer on the board" for a question, "Write your decision to
   agent-4114" for a decision ([the rule](#handoff-of-a-gate)). The words are
   in the row at 1280 px and at 390 px, and the row keeps its height. When a
   gate is not shown, the link below the rows counts and names the gates that
   are missing ("2 more gates: Decision 'cutover', Question from agent-4131")
   and counts the other current rows that are not shown. Rows with one cause
   share one row ("6 deliveries failed with the same code", with the age of
   the oldest), so that one cause cannot fill the places. A gate is never part
   of such a group. A row opens its own detail on the screen "Needs you". With
   no row this is one grey line: "Nothing needs you."
3. **Lines**, one row for each line, trouble first. Each row: the name, which
   is the link; the marks as one picture with its sentence of counts; in
   colour, the agents that need the owner or are stalled; the queue (items
   that wait, and the age of the oldest); the agent with the highest fresh
   fill of its context window, under the word "context" ("context: agent-4107
   92% used"); the time of the last activity. A fill that was measured more
   than 24 hours ago is never the figure of a line. A row is one line high at
   1280 px. With the seed, eight whole line rows are on this first screen: a
   row counts when it ends above the lower edge of the window.
4. **Idle lines**, one block below the rows. A line is idle when every agent
   in it is idle, none is at 90% of its context window by a fresh measurement,
   nothing waits in a queue and no current row needs the owner. A campaign
   with no agent online is idle by the same rule: it is in this block only
   when nothing waits in its queue and no current row needs the owner. A line
   with an open gate is never in this block. With three or more such lines
   they are drawn together, each as its name, its marks and its number, side
   by side. The picture of an idle line holds at most 30 marks; with more it
   says how many are not drawn ("+12 more"), and the number beside it is
   always the full count. The live plant has a long tail of projects with one
   idle agent; this block is where they go.

Below the lines, at both widths: **Unanswered requests**. This is a list of
the oldest directed requests from online senders that have no causal reply, five at
most. Each entry: the sender, an arrow, the recipient, the age of the request
("agent-4102 → agent-4107, no reply for 1 h 04"). The label of the sender is
the link to that agent. The heading says what the list is and how many there
are in all ("Unanswered requests (12 total)"). The list comes from N9. It
is not a list of registered waits and not a list of custody: those are shown
on Line and Station under their own names ([section
3](#waits-five-separate-things)). An entry says that a reply is expected, not
that the sender has stopped. With none: "No request is without a reply."

Then, at 1280 px only: the three newest entries of the shift activity, with
the period and a link to the rest. The preview shows only types that have a
dated source. It says in one sentence what it does not cover: "completed,
decided and landed: not available".

First screen at 390 by 844 px, above the fixed bar of screens: the top strip;
the census and the bar of states with its numbers; the three figures in a
short form, a number and a few words each; two rows of "Needs you" in a short
form, gates first, each gate with its handoff words; the link that counts and
names the gates that are not shown and counts the other rows; then two whole
line rows, each as a block: name and last time, the marks with their sentence,
the counts. In the short form the figure "Capacity" keeps both labels:
"Context of agent-4107: 92% used" and "Quota of Team A, weekly window: 88%
used". A percent never stands on this screen without the word for what it
measures. A line row is whole when it ends above the bar of screens. A row
that the bar cuts does not count. No target is made smaller to reach this: a
button, the freshness control and the bar stay 44 px high. The phone shows no
preview of the shift activity. With the seed the whole phone page is at most
2,500 px tall.

With a failed source the band under the strip is one line at both widths,
however many sources failed. It names each failed source in a word ("Not
readable: panes"; "Not readable: panes, windows, quota") and opens the list of
the freshness control. Two states are kept apart, and each has its own test:

- **One failed source.** The two whole line rows stay above the bar at 390 px.
- **Several failed sources** (the state "Degraded"). At least one whole line
  row stays above the bar at 390 px.

In both states a failed source changes only its own cells. The rows of the
lines, the gates and the current rows that come from sources that work are
drawn as in the normal state, and their targets keep their size.

The budget for the height of Plant is in [section 6](#performance-budget).

Checked against the live plant. On 2026-11-29 at 17:45 PST the lead fed
version 1 of the prototype with the live reads, privately and for a look
only (63 agents in 15 lines, 7 rows that need the owner), beside today's
landing page of 3,601 px and 7,229 px. That look found two rules that the
invented data had not shown: the idle lines, and the shared row for rows
with one cause.

### Needs you

First screen at 1280 px: a headline ("10 rows need you: 4 gates, 6 agents
wait"). Then the rows in three groups, named by what the owner does:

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

The order of rows is one rule, here, on Plant and on a phone. It is applied to
the whole list before any cut to four or to two rows.

1. The owner's gates first: open decisions and questions for the owner. A gate
   with no agent waiting is still a gate, and still first.
2. Then by the number of distinct agents that wait, most first.
3. Then by group: "Answer" before "Unblock" before "Look at".
4. Then the newest first, by the time the row opened.
5. Rows that are still equal are ordered by their key, so that every read
   gives the same order.

Rules 2 to 5 also order the gates among themselves. So a gate stays in sight
when many other rows arrive at once, and a row that was sent to the owner is
never above an open decision. On a phone, and wherever the list is cut, the
page counts and names the gates that it does not show.

Each row has a typed key of the form `type:source-id`. The ID is the ID of the
object in the store that the row is about ([section 3](#rows-of-needs-you)). A
row is one line: type, title, line and agent, age, number waiting.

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

A control says, before the owner uses it, whether it is available for this
exact target, and if not, why: "not next: 2 earlier ones first", "already
ended", "a session holds it", "needs a decision of the owner". A detail that
the page holds only in part says so ("3 of 11 recipients read"). A row "Sent
to you" is a delivery in the owner's inbox. A reply does not take it out of
the inbox; only an acknowledgement does, in the order of the inbox ([section
5](#5-operator-actions)).

#### Handoff of a gate

A gate is answered in one place, and its row says where, in words that are
seen at 1280 px and at 390 px without opening the row. A reader of the row
must not have to guess whether to tell an agent or to go to the board.

- **Question**: "Answer on the board". A question of the board is answered on
  the board, not by a message to the agent that asked. It has this one way to
  answer: its row and its detail offer no "Reply" and no "Write". When the
  server has no checked destination, or the ID of the card is not known, the
  words are "Answer on the board at home", and still no other way is offered.
- **Decision**, also of a workstream: "Write your decision to agent-4114",
  with the label of the agent that waits for it. This opens the action "Write"
  for that agent, where it is available ([section 5](#5-operator-actions)).

The words are the one action of the row and stand where the action stands. The
row keeps its height: one line at 1280 px, its short form at 390 px. When the
words are a control, its target has the required size: at least 24 by 24 px,
and 44 px high at 390 px. A link to an outside destination is made only when
the server has a checked template for it and the row holds the typed ID. Else
the words are plain text that says where to answer ("Answer on the board at
home"), and there is no link. The same words are on Plant, on "Needs you" and
in the detail of the row.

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
   one line with their number ("+2 offline"). It unfolds into a list that
   can only be read: label, role and when the agent was last seen. An entry
   of that list is not a link, because an agent that is not online has no
   station screen.

An open request is said in plain words, with its direction: "no reply yet from
agent-4107, 1 h 04". It says that a reply is expected. It does not say that
the sender has stopped work. A request to a response group gives true counts
from the group itself: "2 of 3 replied". Here 3 is the number of admitted
members of the group and 2 is the number of members whose reply counts. The
members that have not replied are named. A reply that does not count is named
and not counted: "1 late reply", "1 duplicate reply", "1 reply that matches no
member". The line also says when a delivery of the group was cancelled ("2 of
3 replied, 1 cancelled"), how the group closed ("closed: all 3 replied",
"closed with 2 of 3", "closed, not complete"), and when the read does not
cover every member ("at least 2 of 3"). A request to one agent with no group
is a direct request; it is not drawn as a group of one. A registered wait is a
separate line: "registered wait on agent-4107, until 15:00".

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
  oldest; then the deliveries themselves, oldest first, ten at most, with
  the number of the rest. Each delivery has its kind, its sender, its age,
  its state (pending, held by a turn, ended) and the control "Cancel this
  delivery", or the reason why that is not available. Each delivery is a
  target of its own with its own ID: a request to eleven agents has eleven
  deliveries. **Open requests**: those that it sent and that have no reply
  yet, and those sent to it that it has not answered. **Registered
  waits**: its own, each with "Cancel this wait" or the reason why not, and
  those of others on it. **Messages**: the newest ones that it sent or
  received, as envelopes. Each has "Read this message", which reads that
  one body and no other.
- Right: **Context room**: "92% used, 8% left" and a bar with a mark at 90%;
  tokens used and window; compactions; when it was measured. **Agent**: line
  (and "also in"), role, harness and model, subscription or "not known", pane,
  time online. The pane is named as Herdr names it for a person: the number of
  the workspace and the tab ("Herdr #12 · tab 4"), not the pane ID. The page
  does not focus the pane. **Helper conversations** of this agent, as a count
  and a list of label and state. The task text of a helper conversation is not
  shown. Then the action "Write to agent-N". Its form offers "Replace my
  earlier notice" where the owner has a notice to this agent that may be
  replaced, and says why not where it may not. "Reply" is not an operation of
  today, for a campaign member or for any other agent: where its control is
  shown it reads "Not available: needs a decision of the owner".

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

A reading of the window is valid when the window is a positive number of
tokens and the tokens used are a finite number of zero or more. A fill
above 100% is drawn as a full bar with the words "over 100% used, as
measured", and is counted in the band "90% and more". Any other reading is
"not known: the reading is not valid" and is counted as "not known". So
every agent is in exactly one count. The number in a queue and the age of
its oldest item come from one query over the same rows, the eligible
pending deliveries; a list that is cut to ten changes neither.

At 390 px the two columns stack, the left one first.

### Capacity

First screen at 1280 by 800 px and at 390 by 844 px. Parts 1 and 2 are on the
first screen at both widths, without scrolling. At 390 px they are above the
bar of screens, in the same frame.

1. **Context at risk.** One row for each online agent at 90% or more of its
   window by a measurement of the last 24 hours, highest first: label, line,
   "92% used", "measured 1 min ago", compactions, state. The part and each row
   name what is measured: the heading is "Context at risk", and at 390 px a
   row reads "Context of agent-4107: 92% used, measured 1 min ago". The label
   is the link to the agent. With more than five rows a link leads to the
   rest. With none: "No agent is at 90% or more by a fresh measurement."
2. **One usage measure** (owner decision 1). One line, directly below the rows
   of part 1: the subscription window with the least left, among the windows
   with a valid fresh reading. Its label names the account and the window,
   then the reading follows: "Quota of Team A, weekly window: 88% used of the
   allowance of this window, read 4 min ago". It is a measure of quota, not of
   context room. The two labels, "Context of AGENT" and "Quota of ACCOUNT,
   this window", are both in the frame, so that a context figure cannot be
   taken for usage. With no such reading the line says which case holds:
   "Quota: not available, needs a decision of the owner"; "Quota: not readable
   since 14:10".
3. **Context room of the plant**, as counts in four bands: under 50%, 50 to
   75%, 75 to 90%, 90% and more. Only fresh measurements are in the bands.
   Two more counts stand apart: "historic", for a measurement older than 24
   hours, with the age of the oldest; and "not known", with the reasons
   (CAIRN-866). The six counts add up to the census. A historic or unknown
   fill is not counted as fine, and it raises no colour. On the live store
   46 of 60 measurements are older than a day (digest).
4. **Quota of each subscription** (owner decision 1). One row for each
   subscription that the map of N7 knows: its name, its harness, and the
   agents online that are bound to it. A subscription stays in the list when
   the usage service sends no row for it: its agents are still counted, and
   its quota reads "the service reports no reading". Sessions with no binding
   in the map are the row "subscription not known". These counts add up to the
   census. A binding says which account a session uses. It does not prove that
   a window applies to the model of that session: the row says what a window
   applies to only when the service says so, else "the service does not say
   what this window covers". For each window, in words: what is used and what
   is left, in percent of the allowance of that window; the window by name
   ("5-hour window", "weekly window"); when it resets; and the age of the
   reading. "38% used, 62% left of the weekly window, resets in 3 d 4 h, read
   4 min ago". A percent is valid when it is a finite number from 0 to 100
   with no sign. Any other value is not drawn and not ranked: the window reads
   "not known: the reading is not valid". The time of reset, whether a reading
   is too old, and whether its window has ended come from the provider's own
   values (`resets_at`, `freshness`, `stale_after_seconds`), not from a rule
   of the page. A reading whose reset time has passed is historic and is never
   the least left. Under 15% left the row is amber. The bar shows use. It has
   a mark at the limit, with the words "limit: 15% left". Time is a second
   thing: only when the service names the length of the window, the bar has a
   tick of another shape for the share of the window that has passed, with its
   own words beside the bar ("62% of the window has passed"), so that time
   passed is not read as use. A window that the service does not name is still
   shown, with its number: "39% left of a window that the service does not
   name". The page does not guess its period or its model. A reading that is
   too old shows no bar: the last reading in words, and its age.
5. **Tokens** (owner decision 1). One total with its unit and its scope: "41.2
   million tokens, all harnesses on this host". Its period is the UTC day so
   far, with the boundaries by name: "29 Nov, 00:00 to 22:26 UTC". This is the
   count of one UTC day as the token service keeps it, not a rolling 24 hours,
   and the page says so. Its fidelity, as the token service reports it, and
   what the service leaves out, when it says so ("not counted: NAME"). Its own
   age. A link opens the usage page of the host for the detail. No graph by
   harness.

The band says once: Cairn knows no prices. Quota left and tokens used are
two different measures, and neither is a cost in money.

The reading of quota and the reading of tokens have separate ages and fail
apart. One can be shown while the other is "not readable".

At 390 px the parts stack in this order. A quota row is a block. What holds
for every row (what the percent is a percent of, and that this is no cost) is
said once for the part, not in each row. Each row keeps its scope, its window,
its unit and its age.

### Shift activity

First screen at 1280 px: the choice of shift (8 hours, 24 hours, 7 days),
with the start and the end of the period as clock times; one line of totals
for the whole period (replies, started, handoffs; and completed, decided
and stopped where their dated source exists, else "not available"); a
filter by type; then the entries, newest first, one line each: time, type,
line, agent, what happened, and the tracker item as a link.

- Each total comes from its own count over the whole period. The list holds
  at most 500 entries. When the period has more, the total is larger than
  the list, and the list says "500 of 1,204 shown".
- Types of entry: completed; decided; reply; started; stopped; handoff;
  compaction; an action of the owner. Each type has one timestamped source
  ([section 3](#entries-of-shift-activity)).
- Where a type has no such source, or has one only from some day on, the
  totals say "not available", or "not available before" that day. They
  never say 0 for what is not known. Landed has no source today.
- The page keeps four things apart. **Reported**: an agent said in a message
  that something is done; this is a reply and nothing more. **Decided**: a
  decision of the ledger became settled. **Completed**: an assignment of the
  ledger got the status completed. **Landed**: a commit is on trunk, checked
  after the push. Completed and decided have no dated source today: until the
  transition journal of [section 3](#entries-of-shift-activity) exists, this
  screen has no entry and no count of them and says "completed: not
  available", "decided: not available". Until owner decision 2 it has no entry
  and no count of landings; it says "landed: not available".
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
| N1 plant | One read for the first screen, over every online session: for each session its ID, label, line ID, "also in", the facts of its state and its queue counts; for each line its counts; the totals; the coverage (helper conversations counted as agents, capped reads). Built as batched projections: a fixed number of statements over all lines at once, not one campaign read (E2) for each campaign ([section 6](#performance-budget)). Also sent on a stream (`GET /api/swarm/stream` with no campaign) when it changes. | Today the landing read leaves out campaign members, and it costs about one second (CAIRN-874). |
| N2 needs | The rows of "Needs you" for the whole plant in one list: for each row its typed key, type, line, whether it is a gate, its cause for grouping, since when, the agents that wait by label, and the coverage of that count. From one batched projection over the plant, with the row rules of E1 and E2; not from one E2 read for each active campaign. | Today the rows are split over the landing page and each campaign page. |
| N3 agent | The detail of one session by label, in a campaign or not: session, custody, queue, open requests, registered waits, context room, its helper conversations (label and state only), its newest messages as envelopes. | Today the detail is inside E1 or E2, by where the session belongs. |
| N4 shift | Entries since a time, newest first, at most 500, each with a typed identity; and, apart from the list, one count for each type over the whole period. Only the sources of the table "Entries of shift activity". | "What happened" has no read today. |
| N5 quota and tokens | Two services of the host, read on loopback, each by its own reader with its own age and status. The usage service (`agent-usage-quota-observations/1`): for each account its windows with `remaining_percent`, `resets_at`, `duration_seconds`, `freshness`, and whether the window could be named. The token service (`token-dashboard.daily-burn.v1`): tokens by UTC hour and day, with `fidelities`. The targets are names in the server's configuration, with no credentials. Each answer is bounded in size and in time. | Capacity. **Owner decision 1.** |
| N6 landing evidence | One notice for each push to trunk that succeeded, published after the push by the landing tool (`git-land`), a trusted producer: project, commit hash, first line, agent. The notice wakes nobody and is not recalled into any prompt. The other way, reading local git from the server, is not recommended. | "What landed" in the plain sense. **Owner decision 2.** Not on the default page before that. |
| N7 subscription of a session | The binding of each session (`agent_session.binding`, in the store today) and a map from binding to the account name of the usage service. The map is a file that the server reads at start; it holds names, no credentials. A binding with no entry is counted under "subscription not known". | To say which agents are bound to an account with a low reading, and to make the counts by subscription add up to the census. A binding does not prove that a window applies to the model of a session. The map does not come from the usage service, so a binding stays known when that service sends no row. Built with N5. |
| N8 names of panes | The number and label of the Herdr workspace and tab of a pane, read with the pane state (an addition to E3). | So that a pane is named as the owner sees it in Herdr. |
| N9 requests and replies | For each open request in the scope of the screen: the request event, the sender, and for each recipient its own delivery ID and the state of that delivery. For a direct request: whether a reply from the recipient names the request as its cause. For a response group (`agent_response_group`): its state (open, collected, partial, incomplete); its admitted members (`agent_response_group_member`), each with its own delivery and the one reply that counts for it; and the replies that do not count, with their disposition (`agent_response_observation`: duplicate, late, unmatched). Also `expect_by`, and whether the read covers every recipient. Scoped as the screen is: the subject of one row, one line, one agent, or the five oldest from online senders on the plant. | The capped lists of recent deliveries in E1 and E2 do not prove who has replied. |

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
- **Fan-in.** For a request with a response group the count is "replied of
  members". The denominator is the number of admitted members of the group,
  which is fixed when the request is sent (`agent_response_group_member`). The
  numerator is the number of members that have a reply that counts
  (`response_event_id` of the member). The page does not work this out from
  "same sender and same cause" in the message log.
- A reply that the store observed and did not count is named by its
  disposition and adds nothing to the count: a duplicate (a second reply of
  one member), a late reply (after the group closed), an unmatched reply (it
  names the request, but its publisher is no member, or it went to another
  destination). A reply by a successor after a handoff counts only when the
  store counted it.
- The members that have not replied are named. A cancelled delivery, the way
  the group closed (collected, partial, incomplete) and a read that misses a
  member are each said in words. An open group with members missing is not
  called stalled. A member whose delivery was cancelled is still an admitted
  member and stays in the denominator: three counted replies of four members,
  one of them cancelled, read "3 of 4 replied, 1 cancelled". An unmatched
  reply is never counted: a third reply that matches no member leaves "2 of
  3".
- A direct request to one recipient is a separate obligation. It is not part
  of a group. A reply matches it only by destination and correlation: the
  reply went to the sender of the request, and it names that request as its
  cause. The same publisher alone is no match.
- The page shows direct relationships only: this sender, this recipient.
  It does not rank by chains of waits; the age of a message or membership
  of a line does not prove such a chain.

### Rows of "Needs you"

Each row has a typed key, `type:source-id`, so that a row is the same row on
every screen and after every update. The ID is that of an object in the store
that can be read again by itself. Rows are grouped only as this table says.

| Type | Key | Grouped as one cause when | Gate |
| --- | --- | --- | --- |
| Question | `question:` and the ID of the board question. | Never. | Yes. |
| Decision | `decision:` and campaign, kind and item key of the ledger item. | Never. | Yes. |
| Decision of a workstream | `workstream:` and the ID of the workstream. Its type word on the page is "Decision". | Never. | Yes, when it asks the owner. |
| Sent to you | `sent:` and the ID of the delivery to the owner. | Never. They are shown in the order of the owner's inbox. | No. It is current while its sender waits. After a reply it stays in the inbox, and is standing by the rule of section 2, until it is acknowledged. |
| Your turn | `turn:` and the session ID with its execution. | Never. | No. |
| Escalation | `escalation:` and campaign and item key of the ledger blocker. | Never. | No. |
| Stalled | `stalled:` and the session ID with its execution, and the check. | Same check in the same line. | No. |
| Failed | `failed:` and the ID of the delivery that failed. | Same failure code. | No. |
| Timed out | `timeout:` and the ID of the wait. | Same dependency event. | No. |
| Checkpoint | `checkpoint:` and the ID of the request event with its `expect_by`. | Same line. | No. |
| Stopped | `stopped:` and the ID of the stopped session. | Always one row for all, with their number. | No. |
| Handoff due | `handoff:` and the campaign. | Never. | No. |

A row is made in five steps, in this order:

1. **One row for each object.** Rows are made from their source objects and
   known by their key. The same object read twice, or seen from the plant and
   from a campaign, is one row.
2. **Each row by itself.** Whether the row is a gate, current or standing,
   which agents wait on it, and which action is available for it are decided
   for the row alone, from its own object.
3. **Then grouping.** Rows with one cause become one group row. The group has
   a key of its own (`group:` with the type and the cause) and lists the keys
   of its members. Its number is the number of members. Its age is that of the
   oldest member. Its number waiting counts each agent once over all members.
   A member keeps its own detail and its own action. Standing members go to
   the fold and are not in the number of the group.
4. **Then the order** of section 2.
5. **Then the cut** to four or two rows, with the count of what is not shown.

The agents that wait on a row are the union of two sets of online agents: the
senders of a directed request to the subject of the row with no reply yet, and
the owners of a registered wait on it. An agent is known by its session ID at
its current execution; a wait of an earlier execution does not count. The
request or the wait that makes an agent wait is kept with the row, so that the
detail can name it. For "Sent to you" the subject is the owner and the agent
that waits is the sender, when it is online. Where a type has no subject that
an agent can address, the row shows no number. A gate needs no agent that
waits.

### Entries of shift activity

An entry exists only when a record that cannot change gives its time: one
record for each change. Three things cannot date a change. A ledger item's
`updated_at` says when the item last changed, for any reason. The event that a
ledger item links to (`event_id`) is the request that came in with the
operation; its time is the time of that request, not of the change of status.
The latest state of a session, or a counter that only grows, holds one value
and cannot date a change that happened twice.

| Type | Timestamped source | Identity of the entry | Today |
| --- | --- | --- | --- |
| Reply | An `agent_event` of kind response; the time of the event. | The event. | Available. |
| Completed | A record of the transition journal: item, old status, new status, time (built in CAIRN-915, see below). | The item and that record. | From the cutover of the transition journal. |
| Decided | The same journal, for a decision that became settled. | The item and that record. | From the cutover of the transition journal. |
| Started | `agent_session.started_at`. | The session. | Available. |
| Handoff | The coordinator handoff record; its `created_at`. | The handoff. | Available. |
| Action of the owner | The event that the action published. | The event. | Available for "Write". Not available for acknowledge and cancel. |
| Stopped | A record that is written once for each stop and has its own time: a capture row of the session with the hook `SessionEnd`. The session row itself is not such a record: a later start writes over it. | The session, its execution and that time. | Available where the harness reports the hook. Else not available. A session that only lost its heartbeat gets no entry. |
| Compaction | A capture row of the session with the hook `PreCompact`: one row for each compaction, with its own time. | The session and that time. | Available where the harness reports the hook. A counter, or one stored time that a later compaction can change, dates nothing: not available. |
| Landed | N6: the notice of the landing tool, published after the push was checked. | The project and the commit hash. | From the first notice of the trusted producer (built in CAIRN-918). |

- **The transition journal (proposed).** Today nothing in the store dates a
  change of a ledger status. The proposed journal writes one record for each
  change of status of a ledger item: the item, the old and the new status, and
  the time. A record is added and never changed. The day of its first record
  is the **cutover**. From the cutover every completion and every decision has
  an entry and is counted. Before the cutover, and for as long as the journal
  is not built, the page says "completed: not available" and "decided: not
  available", in the totals, in the figure on Plant and at the end of the list
  ("before DATE: not available"). It never fills the gap from `updated_at` or
  from a linked event. **Built (CAIRN-915):** `cairn.campaign_ledger_transition`
  (migration 097), written by a trigger on the ledger, so every write path
  records its changes; records are append-only.
- **Dependencies.** Completed and decided depend on the transition journal
  ([slice 6b](#8-slices)). Landed depends on owner decision 2 and N6 (slice
  9). Replies, starts and handoffs depend on nothing new.
- **Landing notices (built, CAIRN-918).** `cairn.landing_notice` (migration
  098) holds one row for each project and commit. Only the profile `git-land`
  (`agent/git-land`) may write it, through the operation `landing-notice`.
  It is not an agent event: no delivery, no memory record. See
  [landing notices](../git-integration.md#landing-notices).
- **Four things, four sources.** A turn that ended is a state of a pane, not
  an entry. A decision and a completion are records of the journal. A landing
  is a notice that the landing tool sent after it checked the push. None is
  worked out from another, and a reply that says "done" is a reply.
- **Idempotence.** An entry is known by its type and the identity in the
  table. The same source read twice, or sent twice on the stream, gives one
  entry and counts once. Two real changes of one item are two entries.
- **Edits after the fact.** An edit of a completed item does not move its
  entry and does not make a second one. A period is counted by the time
  of each record: a change at 07:59 and one at 08:01 are in two shifts,
  and the counts of 8 hours, 24 hours and 7 days are each counted alone.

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
| Plant | Figure "Shift activity" | N4, the counts for 8 hours of the types that have a dated source; "not available" for the others. |
| Plant | Four rows of "Needs you" | N2: key, type, title, since, waiting agents, action. |
| Plant | Line row: name, kind | N1: line ID and name. |
| Plant | Line row: marks and sentence | N1 and E3, one mark for each online session of the line. |
| Plant | Line row: offline count | N1: members that are not online. |
| Plant | Line row: queue | `flow.by_member[].pending`, `oldest_pending`, summed for the line. |
| Plant | Line row: highest fresh fill | E3 `window.windows`, fresh measurements only. |
| Plant | Line row: last activity | N4, newest entry of the line. |
| Plant | Unanswered requests: the five oldest pairs from online senders and the total for all senders | N9 for the plant. |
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
| Line | Agent row: open requests and fan-in | N9 for the line: members and counted replies of the response group. |
| Line | Agents that are not online | E2 `members` that are not online: label, role, last seen. Read only. |
| Line | Agent row: registered waits | `flow.waits`; `flow.by_member[].waits_on`. |
| Line | Agent row: context room | E3 `window.windows[]`; `context_room.by_agent[].compactions`. |
| Line | Messages | E5, or `events` of E1 for a project line. |
| Line (project) | Agents, messages | E1 `agents`, `flow`, `events`, by `session.project`. |
| Station | All parts | N3; pane from E3 `herdr.panes[]` and N8. |
| Station | Deliveries of the queue, each with its own ID and state | N3, from `agent_delivery`; for a group, the member row of N9. |
| Station | Tracker link | `plane_issues`, with `--plane-url`. |
| Station | Subscription | N7. |
| Capacity | Context at risk, bands, historic, not known | E3 `window`; `measured_at` decides fresh or historic; N1 for the census. |
| Capacity | One usage measure | N5, the usage reader: the valid fresh window with the least left; the name from N7. |
| Capacity | Quota rows | N5, the usage reader; agents online for each: N7 and N1. A subscription with no row of the service stays, from N7. |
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
| One source failed | Exactly one of panes, windows, quota or tokens fails while the store answers. | The control is amber: "Live in part: panes not readable". The band is one line and names the source and since when. Only the parts that need this source change, as the tables below say. Every other part is as in "Normal". |
| Degraded | Two or more of these sources fail while the store answers. | The control is amber: "Live in part, 3 sources failed". The band is still one line and names each failed source; the list of the control gives each its age. Each failed source changes only its own parts. This state has its own test; it does not stand in for the state "One source failed". |
| Census not valid | A check of identity of the census fails (section 1). | No current total and no bar of states; "Census not valid" with the check that failed; the last good total only when marked as such. Writes that depend on the census are off with the reason. Browsing stays. A missing quota row is not this state. |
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
- **Links are not writes.** Moving between screens stays on. A link out (the
  tracker, the board, the usage page) stays on when its destination comes from
  the server's configuration and a typed ID that the last good snapshot holds;
  it is marked "as of 14:26". When the exact destination cannot be made from
  what the page holds, there is no link, and the words say why ("the question
  is not known to this page: open the board at home").
- **Coming back.** The page tries again by itself, first after 1 second, then
  at twice the time up to 30 seconds, each time with a random part of at most
  a fifth, so that many tabs do not return at the same instant. Each new
  stream has a new epoch.
- **What turns the actions on.** An action with an effect is on only while the
  page holds a snapshot for which all of this holds. The store says that it is
  healthy: a positive status, not the lack of an error. The snapshot is for
  the scope of the route that shows the action: on Station that agent, on a
  line that line; a snapshot of the plant turns on no action there. It came on
  the stream of the present epoch. Its age is known and is at most 10 seconds.
  For a write that names an agent, the census is valid. A snapshot with no
  status or no age, and a store that is failed, partial or lost, never pass. A
  stream that connects and sends only host data turns nothing on.
- **Nothing else is cleared.** The return of the store ends the state "Stale"
  and nothing more. A failed reader of panes, windows, quota or tokens stays
  failed until its own fresh reading arrives.
- The server checks every action again, whatever the page believed.
- The page returns to normal without a reload, and keeps focus, the chosen
  row and the scroll position.

### Five sources that fail apart

Each source has its own last good reading, its own age and its own status. A
status is one of a few fixed words: live, old, not readable, not set up.
Beside the status the page may show one fixed reason from a closed list: not
set up, not reachable, timed out, refused, answer not valid, answer too large,
reading too old. A reader maps its error to one of these codes before anything
is built for the page; an error that fits none is "not readable". The page
never shows the error text of a collector, and no such text is in an answer of
the server.

The five sources fail apart and come back apart, on every screen:

| Failed source | Plant | Line and Station | Capacity | Needs you and Shift activity |
| --- | --- | --- | --- | --- |
| Store | As it was, "as of 14:26". Actions off. | The same. | The same. | The same. |
| Panes | A bar of three parts and one sentence. | "busy" or "idle" as the agent reported; the pane reads "not readable". | The state of an agent reads as reported. | "Your turn" rows may be missing, in one sentence. Shift activity: no change. |
| Windows | The figure "Capacity" and the fill of a line show the last good values with their age, grey. | The fill is the last good value with its age; no red. | Context at risk is headed "last good values, reader failed since 14:30"; the bands are "as of". | No change. |
| Quota | The usage measure of the figure reads "quota: not readable since 14:10". | No change. The name of the subscription stays (N7). | The usage measure and each row: the last reading in words with its age, no bar, no amber. The rows and their agents stay. | No change. |
| Tokens | No change. | No change. | The last good total stays, labelled on the value itself: "41.2 million tokens, last good reading 14:10, not readable since 14:25". | No change. |

A **last good value** is a value that was read before its source failed. It is
a dated, neutral reading: the words "last good" and its time are on the value
itself and not only in a band. It raises no alarm: it has no amber and no red,
it draws no filled bar, it is in no fresh band of Capacity, it is not in a
count of agents at risk now, and it does not sort a line to the top. The
failure of one source changes no value and no age of another source: a token
total that was read after the windows reader failed stays as it was read and
does not go back to an older one. A source returns alone: when its own reader
gives a fresh valid reading, its parts are normal again, and no other source
changes.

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
| Quota (usage service) | 5 min | The service's own `stale_after_seconds`, or two missed reads | No bar and no amber. The last reading in words with its age, or "not readable since 14:10". A subscription whose row the service drops stays, with its agents. | The token total. Everything else. |
| Tokens (token service) | 5 min | 15 min | "Tokens: not readable since 14:10". A last good total keeps its own label and age on the value. | The quota rows. Everything else. |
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
  and a mark at the limit. The limit is also said in words where the bar
  is: "limit: 90% used" on Line and Station, "limit: 15% left" on a
  quota row. The same words are on Plant, Line, Station and Capacity:
  "92% used", never a bare "92%". The share of a window that has passed
  is time, not use: it has its own shape and its own words.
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

Every action is a button or a link. None shows a command. Seeing an agent on
the page gives no permission to act on it. The server decides each time.

A control names its exact target: this delivery by its own ID, this wait, this
message, this agent. It says before it is used whether it is available, and
when it is not, it is shown as unavailable with one fixed reason:

- **The agent is in no campaign**: "Not available: needs a decision of the
  owner" (owner decision 3).
- **The operation is only proposed**: "Reply" does not exist today for any
  agent, a campaign member included. Its control reads "Not available: needs a
  decision of the owner", on Station and in the detail of a row, until owner
  decision 3.
- **The target has ended** (a delivery that is settled, failed, cancelled or
  replaced; a wait that is resolved; a request that closed): "already ended",
  with the final state.
- **A lease holds the target** (a session or a turn has taken the delivery):
  "held by agent-4107 since 14:02". The page offers no acknowledgement and no
  cancellation for it while the lease lives.
- **Not next** (acknowledge only): "not next: 2 earlier ones first".
- **The page is not live**, or the census is not valid: the reason of [section
  4](#4-states).

Nothing on the page acts on a target that it cannot name exactly.

**The handoff of a gate is in its row.** The row of each gate shows as words
where the owner answers, at 1280 px and at 390 px: "Answer on the board" for a
question, "Write your decision to agent-N" for a decision ([section
2](#handoff-of-a-gate)). A question of the board has one way to answer. It is
not answered by a message to an agent: its row and its detail offer no "Reply"
and no "Write". The row keeps its height, and a control has the required
target size. A link to the board, or to any outside destination, exists only
when the server has a checked template for it and the row holds the ID of the
question ("Links out" below). Else the words say where to answer ("Answer on
the board at home"), there is no link, and still no other way is offered.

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
| Read a message | Needs you, messages | An event in the log of the line it is opened from, or one with a pending or leased delivery to the owner that this page owns. | `GET /api/swarm/event`, for that one message. The body is read only then, at most 16 KiB. A list of messages, also the list of the owner's inbox, shows sender, kind and age, and no part of a body. | Outside that scope the answer is the same "not found" as for an unknown event. |
| Acknowledge one delivery to me | Needs you, rows "Sent to you" | The oldest eligible delivery to the owner in the collection, on its owner page. Every other row says "not next: 2 earlier ones first" and links to the oldest. | `action/acknowledge` with the delivery that the page expects. One delivery at a time, in order. | When the head has changed the server answers with a conflict and the new head; nothing is acknowledged. A delivery under a live manual lease is refused, and the row says that a session holds it. A closed campaign cannot acknowledge. A reply does not acknowledge: see "Reply, acknowledgement and the order of the inbox" below. |
| Write to an agent | Station; Needs you (decision, stalled, handoff) | The current root, an active member or a role address of an active campaign. | `action/send`: a request or a notice, delivered at the agent's next turn. The page shows it as sent and not yet seen until the agent takes it. | A target that is no longer eligible is refused with the reason, and nothing is sent. |
| Replace my earlier notice | Station, in the form "Write" | A notice from the owner to the same recipient, where every notice that it replaces belongs to a campaign event. Only the owner's own notices. | `action/send` with `supersedes`. | Else the whole send is refused with a fixed message. |
| Cancel one delivery | Station, queue: the control of that one delivery | A pending delivery, named by its own ID, of a campaign event, or one that is live for an active member. A delivery that has ended or that a lease holds shows the control as unavailable with the reason. | `action/cancel-preview`, then `action/cancel-delivery` with a reason and the token of the preview. The preview is for one recipient: it names the recipient, the other deliveries of the same event as context, the state of the group, the reply count, and whether this delivery's reply counts. Exactly one delivery changes. | When those facts change before the confirmation, the server answers with a conflict and a fresh preview, and the owner confirms again. The outcome is "cancelled", "cancel pending" while a turn still holds the delivery, or "already ended". |
| Cancel a registered wait | Station, registered waits: the control of that one wait | A wait in the state waiting whose owner is this agent and is in the campaign. A wait of another owner, or one that is resolved, shows the control as unavailable with the reason. | `action/cancel-wait` with the wait and the owner that the page shows (`expected_owner`). | When the owner of the wait has changed, the server answers with a conflict and the wait; nothing is cancelled. |

### Reply, acknowledgement and the order of the inbox

- **A reply never settles the owner's delivery.** A reply publishes a response
  that names the request as its cause. The delivery of that request stays in
  the owner's inbox, in its place, until the owner acknowledges it. Its row
  then reads "replied 14:02, not yet acknowledged".
- **Acknowledging is a separate step and stays first in, first out.** The page
  asks the server which delivery is next (`inbox_head`) and offers
  "Acknowledge" on that one only. It does not work out the head from its own
  list.
- **After a retry.** A retry with the same `request_id` reads back the result
  of the first try. The page then asks for the head again, so the next
  delivery can be acknowledged; a retry never leaves the page on a delivery
  that is gone.
- **Under a lease.** A delivery that a session holds under a live lease cannot
  be acknowledged from the page. The row says who holds it. It does not stop
  the inbox: the next eligible delivery is offered and can be acknowledged
  while that lease lives. This design did not test today's server for that
  case and claims no fault in it. The implementation tests it (AC-94); if the
  server stops at the leased delivery, that is repaired before slice 2 is
  done.

### Previews in the prototype

The prototype shows one preview with invented data for each of these, and
submits nothing:

| Preview | What it shows |
| --- | --- |
| Cancel one delivery | The one recipient and its own delivery ID. For a request to a group: the other deliveries of the event as context, the state of the group, the reply count, and whether this delivery's reply counts. Exactly one delivery would change. |
| Cancel a wait that the agent owns | The wait, its owner as the page shows it, what it waits for and its deadline. |
| Read a message on purpose | One message: its envelope, the scope that allows the read, the limit of 16 KiB, and that the body is dropped when the detail closes. |
| Write, and replace my notice | The recipient, request or notice, and for "Replace" the earlier notices of the owner that it would replace. |
| Reply (proposed; shown as not available today, for campaign members too) | The request, its sender, that the reply names the request as its cause, and that the delivery stays in the inbox until it is acknowledged. |
| Acknowledge | The inbox in its order. Only the oldest can be acknowledged; every other entry says how many come first. |

Each preview also has its unavailable forms: an agent in no campaign, a target
that has ended, a target under a lease. One pending delivery to an agent in no
campaign is in the invented data, so that the unavailable form is seen on a
real row.

### Links out

Links out are not actions of Cairn. The server makes each link from a template
in its configuration and a typed ID: a tracker identifier that matches the
tracker's pattern, the ID of a board question. The page never makes a link
from text of the store, and never from an address that an agent or a message
supplied. The destinations are: the tracker (`--plane-url`), the board where
the configuration names it, the usage page of the host.

The server checks each configured destination when it starts, and makes no
link from one that fails:

- the scheme is `https`, or `http` for the host's own name or loopback; no
  other scheme;
- the address has no user name and no password;
- the address has no query and no fragment of its own; the template adds only
  the typed ID;
- the host is the one that the configuration names; a redirect is not followed
  by the server.

A link carries no token and no text of the page, and it sends no referrer. A
destination that was refused is named in the server log by a fixed code, and
the row says in words where to go ("Answer on the board at home"). The trust
is as today: the services on the host's name are trusted together, and this
design changes no login.

### Proposed for agents in no campaign (owner decision)

**Built after owner decision 3 (slice 10, 2026-12-01).** Write, replace my
notice, cancel one delivery with its preview and cancel a wait now work for
an agent in no campaign. The store scopes each of them to that one session
and checks, under the collection lock, that it is still online at the
execution the page showed and still in no campaign. Replace takes only the
owner's own direct notices to that session. Reply exists for every agent: on
Station under "Requests to you" and in the detail of a "Sent to you" request
row. It follows AC-73 where CAIRN-867 first said otherwise: the reply does not
complete the owner's delivery; acknowledging stays a separate step in the
order of the inbox. "Not available: needs a decision of the owner" is no
longer shown; the other fixed reasons stay. An open ledger decision that the
owner owns reads "waiting on decision from owner". The text below is the
design as it was before the decision.

Today a send and a cancellation need a campaign, and 57 of 63 online sessions
are in none (digest). Until owner decision 3 these controls are shown as "Not
available: needs a decision of the owner", and the server refuses the
operation. The tracker item CAIRN-902 covers the detail of an agent in no
campaign: a read. It gives no right to write or to cancel. The first four rows
below are a **proposed scope**; no tracker item is known for them.

| Action | The target would have to be | Operation | Conflict and retry |
| --- | --- | --- | --- |
| Write to an agent in no campaign (proposed scope) | An online session of the collection, at its current execution, that is not stopped. | The same `action/send`, on the same delivery path, with a wider rule for who may be addressed. | As for a member. A session that stopped meanwhile is refused. |
| Replace my earlier notice to such an agent (proposed scope) | A notice from the owner to that same session. Today this is refused: a replaced notice must belong to a campaign event. | The same `action/send` with `supersedes`, with a wider rule. | As for a member. |
| Cancel one delivery of such an agent (proposed scope) | A pending delivery to that session, by its own ID. | The same preview for one recipient, then the same cancellation. | As for a member. |
| Cancel a registered wait of such an agent (proposed scope) | A waiting wait owned by that session. | The same `action/cancel-wait` with `expected_owner`. | As for a member. |
| Reply to a request (CAIRN-867, open) | A request that is addressed to the owner and still open. This is new for members too. | A response that names the request as its cause: a causal reply. The sender no longer waits on the owner, and the reply counts in the fan-in when the owner is a member of the response group. The reply does not settle the owner's delivery: that stays in the inbox until it is acknowledged, in order. An acknowledgement alone publishes no reply. | One reply for each request. A request that was cancelled, expired or closed meanwhile is refused, and the page shows its present state. A retry gives one response. |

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
| Plant (N1, and its stream) | Census numbers and coverage. Line ID, name, kind. For a session: label, state, line. Queue counts and ages. Context: label, percent used, time measured. Status words of the sources. For the four rows: key, type, title, line, labels, age, number waiting. For the unanswered requests: the two labels and the age only; no ID, key or summary of the request. For the preview: the fields of Shift activity. | Task text, prompt line, pane title, message body, the summary of a request. |
| Needs you (N2) | Row key, type, gate, title, line, labels of the subject and of the agents that wait, ages, coverage, the fixed sentences of the type, the summary of a ledger item. | Prompt line, pane title, message body, the text of a board card. |
| Line (E2, E5, N9) | The fields of Plant for this line. Role label. "Works on" with its source, which may be the first line of a prompt. Custody, queue, open requests with their one-line summary, fan-in counts and labels, registered waits. Assignment counts. Gate summaries. Message envelopes: sender, recipient, kind, one-line summary. | Pane title, message body. |
| Station (N3, N8) | The fields of Line for this agent. Harness, model, subscription name, pane name, the terminal title of the pane, time online, helper conversations by label and state. | Message body. The task text of a helper conversation. |
| Capacity (E3, N5, N7) | Labels, line, percent used, time measured, compactions, state. Counts of the bands. Subscription names, window names, percents, reset times, ages, status words. The token total with unit, period and fidelity. | Any text from the store other than names. |
| Shift activity (N4) | Time, type, line, label, the one-line summary of the event or of the ledger item, the tracker identifier, the counts. After owner decision 2: project, short hash, first line of the commit. | Prompt line, task text, pane title, message body. |
| Message detail (E4) | One body, at most 16 KiB, with its envelope. | Anything outside the scope of the screen that opened it. |

A text field is allowed by its source, and each is cut to a fixed length: the
summary of an event, the summary of a ledger item, the task text that an agent
reported, the description of a campaign, the first line of a prompt that the
owner typed. No other text is sent. Each route has a projection of its own,
built from its own list; a field that one route may send is not passed on to
another route. A field that holds a forbidden value is left out whole, never
in part. A summary and a body are two fields: a summary never stands in for a
body, and a body is never cut down to make a summary. On Plant an unanswered
request is the label of the sender, the label of the recipient and the age,
and nothing more. No example and no invented text that a screen shows holds an
address with a user name.

**A forbidden value stays forbidden inside an allowed field.** Before a text
field leaves the server, the server checks it against a fixed list of forms: a
token or key of a known shape, the page's own sign-in token, an address that
carries a user name, a password or a token, and the marked classes of the next
paragraph. When a field holds such a value, this order applies:

1. **Omit the field.** The answer holds no part of the text. In its place is a
   fixed code, "withheld", which the page shows as the words "text withheld".
2. **Then the row's text.** When the field is what makes the row readable (a
   title), the row is titled from typed fields only: its type and the label of
   its sender ("Reply from agent-4131").
3. **Never mask in place.** The server does not send a text with a part cut
   out or starred. A text that is cut in part still shows where the secret was
   and what was around it.

The list of forms is a guard, not a proof: it finds the forms that it knows.
The promise that holds without it is the list of fields: nothing that is not
on the list of a route is read into its answer. The check runs on the server,
for a request and for the stream, before JSON is written; the page never gets
the text and so cannot put it into the DOM, an accessible name, an address or
the browser's storage.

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
- **Links.** Only to the destinations of section 5, and only made by the
  server from a checked template and a typed ID. No link carries a token. The
  sign-in link that `cairn swarm url` prints is never on the page.
- **Address, title, storage.** An address, the page title and the browser's
  storage hold no text from the store. Storage holds choices of the owner
  only: the shift, an open fold, the theme. The place on a screen is kept
  for the visit, not across sign-ins.
- **Logs.** The server log holds the route, the status, the time taken, typed
  keys and fixed codes. It holds no summary, no prompt line, no body and no
  text that was withheld. For a failed read it holds the name of the reader,
  the fixed reason code, and a status number of the transport where there is
  one. It does not hold the message of the collector's error, because such a
  message can carry text of the service. The browser gets the fixed status
  word and the reason code, and nothing else.
- **The offline package.** The prototype folder is what the owner and the
  reviewers open. It is built from a fixed list of inputs: the page, its
  style, its script, its invented data, its README and its checks. No live
  read, no log, no screenshot of the live page and no answer of the server is
  an input. The marked strings in it are invented.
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
- **Batched, not nested.** A read of the plant (N1, N2, and N9 for the plant)
  is a fixed number of statements over all lines at once. It does not run the
  campaign read (E2) once for each campaign, and no statement runs once for
  each agent or each row. The number of statements of one read, and the number
  of times that each inner part of a statement runs, do not grow with the
  number of campaigns. The read of one line reads that line only.
- **One snapshot for a scope, replay for a client.** A snapshot is built once
  when the scope changed, and every client of the scope gets that same
  snapshot. A client that returns after a gap gets the events after its own
  cursor from the log window of the scope. That replay builds no new snapshot,
  for this client or for the others.
- **Clean end.** When the last client of a scope leaves, or its connection is
  found lost, the running query is cancelled and the loop stops within 5
  seconds. A tab that is half open (its connection is lost and it did not say
  so) is found within 30 seconds by the keep-alive; the 5 seconds start then.
  A client that returns within the 5 seconds joins the loop that still runs.
  An expired sign-in closes its stream.
- **One named exception, with an end.** Until slice 7 the present page is
  kept. Its route `GET /api/swarm/panes` keeps the readers of Herdr and of the
  transcripts running for 20 seconds after each request, as today. So the 5
  seconds hold for every read of the store, and for the readers when only new
  screens were open. With a tab of the present page open, or closed less than
  20 seconds ago, those two readers may run for up to 20 seconds after its
  last request. The readers are shared: an old tab and a new tab together run
  one reader for each source. The exception ends when slice 7 deletes the
  present page and its route; from then the 5 seconds hold for every reader.
- **Reconnect.** A client that returns continues after its cursor when the gap
  is at most 300 events. Else it gets a new window and the snapshot of the
  scope. A reconnect starts no second loop. A loop, a cursor and the right to
  act belong to one epoch of one scope; a new stream has a new epoch and takes
  nothing from the old one.
- **Under load.** Three cases have their own ceiling. Idle: nothing changes,
  and a tab gets two kinds of small lines. A keep-alive line says only that
  the connection lives. A store observation says that the server read the
  store with success, and when (`tick.db_observed_at`); it is sent after each
  read of the store, also when nothing changed. Actions with an effect need
  the second kind: a connection that lives proves nothing about the store.
  Both kinds together fit the idle ceiling of 5 KB in a minute. High change:
  at most one snapshot for a scope in 5 seconds; changes between two snapshots
  are joined into the next one. Overload: when the traffic ceiling of a tab
  would be passed, the server sends at most one snapshot in 15 seconds and
  marks the stream as "partial: updates are held back", which the freshness
  control shows. Log events that are left out are counted for the client ("42
  events not sent; open the line"). Nothing is left out without that mark.

The ceilings below are proposals. Nothing in this table was measured, on the
prototype or on a server. They are checked on a seeded store with a backlog
like the live one: 100 online sessions in 13 lines, 2,000 open deliveries,
4,400 handled deliveries, 500 ledger items and a log window of 300 events (the
live store holds 4,370 handled rows and 73 ledger items; digest). The seed
also holds delivery attempts in the three kinds that the slow queries read:
direct, by digest, and failed. Their shares are read from the live store when
the seed is built and are written down with the result; this design does not
make them up.

| Case | Reads of the store in a minute | Database CPU in a minute | Traffic in a minute |
| --- | --- | --- | --- |
| No tab | 0, and no read of panes, windows, quota or tokens | 0 CPU-seconds from the page | 0 bytes |
| One tab on Plant | At most 12 | At most 3 CPU-seconds, which is 5% of one core | At most 250 KB at the first load, then at most 200 KB |
| One tab on Plant, nothing changes | At most 12 | At most 3 CPU-seconds | Keep-alive lines and store observations only: at most 5 KB |
| One tab on Plant, every read differs | At most 12 | At most 3 CPU-seconds | At most 12 snapshots and at most 200 KB; above that the stream is marked partial |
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
after one minute of warm-up, on the seeded store. For each minute it reads the
number of statements from the database's own counters, and the bytes sent to
each client from the server. The worst minute counts. The test fails when a
ceiling is passed.

- **CPU by name.** The page's reads use a database name of their own (an
  application name of the connection). CPU time is taken from the database's
  counters for that name, as time on the processor. It is not worked out from
  the clock time of a query, which also holds waiting.
- **Inner runs.** The test counts statements and also how often the inner
  parts of a statement ran (the loops of its plan). It runs with 3 and with 30
  campaigns in the seed and fails when either number grows with the campaigns.
- **Replay.** A client returns after a gap of 10 and of 300 events. The test
  fails when a snapshot is built for it, or when another client of the scope
  gets a snapshot because of it.
- **Last client.** The test closes every client of the new screens and fails
  when a query of the page runs more than 5 seconds later. It repeats this
  with a tab that is half open, and fails when a query runs more than 35
  seconds after the connection was lost.
- **Mixed clients.** With a tab of the present page and a tab of a new screen,
  the test fails when two readers run for one source, or when a reader runs
  more than 20 seconds after the last request of the old tab and more than 5
  seconds after the last new client left.
- **Reconnect.** The test reconnects five times, each with the random delay,
  and fails when a second loop starts, or when an action is accepted before a
  fresh healthy snapshot of the new epoch and of the right scope.

The budgets are in two tables, because their evidence is of two kinds. The
first table needs a server and a store. Nothing in it was measured for this
design, and the offline prototype cannot show it.

| Measure | Today | Budget |
| --- | --- | --- |
| Plant read (N1), server time, on the live store | Median 764 ms for the landing read (digest, 12 reads); 1.17 s in the lead's one read | 250 ms at the 95th percentile with 100 online sessions and the seeded backlog. The digest gives 1,002 ms and 40 ms for the two slow queries before and after one change (CAIRN-874): one warm run of the queries alone, not of the whole read, and no evidence for this budget. |
| Line read (E2) | 80 to 180 ms (lead's reads of the live page) | 150 ms at the 95th percentile. |
| Database time of one open page | 19 CPU-seconds of the database in 65 s, and 2.55 MB sent (digest): a baseline from one run on the live store, which cannot be repeated as it stands | The table of cases above. |
| Time until a change is on the page | 2 s (campaign stream), 5 s (landing) | 5 s for the store, 10 s for pane state, 5 minutes for quota and for tokens. |
| Plant snapshot | Not measured | At most 60 KB for 100 agents before compression. Sent only when it changed. |
| First screen complete | Not measured | 1 s on loopback, 2.5 s on a phone over the tailnet. |

The second table is about layout and size. The offline prototype can measure
these on invented data. Such a result shows that the layout can meet the
budget. It is no evidence for the live page, which is measured again on the
owner's data (AC-33).

| Measure | Today | Budget |
| --- | --- | --- |
| Height of Plant with 100 agents | 3,601 px at 1280 px with 63 sessions online, 56 of them on that page (lead's look) | 2,000 px at 1280 px and 2,500 px at 390 px: two and a half and three screens. |
| Height of Line with 12 agents | 3,167 px with 7 members (lead's look) | 1,400 px at 1280 px. |
| Elements on Plant with 100 agents | Not measured | 1,500. |
| Scripts and styles | 3,160 lines | 150 KB, no framework, no build step, no web font. |
| Redraw | An unchanged answer is not drawn again | The same, by row: focus, a fold, a chosen row and the scroll position stay through an update. |

What the prototype measures for the second table is in
[`checks.md`](swarm-factory-ui-prototype/checks.md). The prototype can show
layout and size. It cannot show server time, database time or traffic, and no
number of the first table comes from it.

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

Each criterion has a number that does not change. A criterion that was changed
in a later version keeps its number. Version 2 added AC-45 to AC-77.
Version 3 adds AC-78 to AC-102, at the end of each list. Inside a list the
criteria stand by screen, not in the order of building; section 8 gives that
order and says what each criterion needs before it can be tested. "The seed"
is a fixture with exactly 100 unique online sessions in 13 lines, three of
them campaigns, with the rows and states of the prototype; with one session
that is a member of two campaigns; and with four open gates of the owner and
one newer ordinary row "Sent to you" that an agent waits on.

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
  number; eight whole line rows. A row is whole when it ends above the lower
  edge of the window.
- **AC-02** The census adds up: the sum of the lines and the sum of the states
  each equal the number of agents online. A session in two campaigns is
  counted once, by the rule of AC-88, and is named "also in" on the other.
  (The sums by context band and by subscription are AC-21 and AC-54.)
- **AC-03** At 390 by 844 px, without scrolling, the page shows the bar of
  states with its numbers and two whole line rows above the fixed bar of
  screens; the page does not scroll sideways at any screen.
- **AC-04** With the seed the page is at most 2,000 px tall at 1280 px and
  2,500 px at 390 px. (How AC-01, AC-03 and AC-04 are measured is AC-78.)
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
  row, also when no agent waits on it. Among the gates, and among the other
  rows, a row with two agents waiting is above a row with one; with equal
  numbers, a question is above a stalled agent; with equal numbers and group,
  the newer row is first; rows that are still equal are in the order of their
  keys. The order is made before the list is cut. (The check on the seed is
  AC-80.)
- **AC-06** Each state has a mark of its own shape. The marks of a line are
  one picture with one sentence that gives the count of each state; a test
  reads the states from that sentence, not from a colour. No mark is a link,
  has hover text or takes keyboard focus.
- **AC-45** Every line has an ID of the form `campaign:NAME` or
  `project:NAME`, or `no-project`, and its address uses it. With helper
  conversations in the seed the plant shows the sentence "N helper
  conversations are counted as agents".
- **AC-46** With the Needs-you part in place, the first screen of Plant shows
  at 1280 by 800 px the count of "Needs you" and four rows, the first of which
  starts above 600 px, and at 390 by 844 px the figures, two rows and a link
  that counts and names the gates that are not shown and says how many other
  current rows are not shown.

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
- **AC-49** A row chosen on Plant or on "Needs you" opens the detail of that
  row. At 390 px the sheet is a dialog: focus moves in and stays in, nothing
  behind it takes focus, and Escape and "Close" return focus to the row. The
  age of the oldest row is words and not a link; the figure is the link to the
  list, where the order is that of AC-36.

Line and Station

- **AC-13** A line screen with 12 online agents shows all 12 by 1,100 px at
  1280 px.
- **AC-14** Members that are not online take one line with their number. (The
  list that this line unfolds into is AC-97; the offline prototype may show
  the number only.)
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
- **AC-51** A request to a response group of three with two counted replies
  reads "2 of 3 replied" and names the third. A member that completed its
  delivery without a reply still counts as not replied. A cancelled delivery,
  the way the group closed and a read that misses a member are each said in
  words. (Replies that do not count are AC-89.)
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
- **AC-56** Before owner decision 2 no screen has an entry or a count "landed"
  other than "not available". An entry or a count of "completed" or "decided"
  is shown only from a dated record of that change; without one the screen
  reads "not available" and names the cutover (AC-90). The period shows its
  start and its end, on the screen and in the figure of Plant.

States, privacy, access

- **AC-23** When the stream is cut, within 15 s the control reads "Not live"
  with the time of the last read, every action with an effect is disabled and
  says why, and no figure changed. Screens, folds, details and links that the
  page holds still open. When the stream returns, the page is live again
  without a reload, and the actions stay off until a fresh healthy snapshot of
  the scope (AC-87).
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
- **AC-59** Each action control opens its own preview with invented data, or
  its own state "Not available" with its reason. No two different actions end
  in the same message. (The previews are AC-83.)
- **AC-60** Marked invented strings are put into the prompt line, the pane
  title, a message body, a board card, a private Council session, the task
  text of a helper conversation and a collector error of the prototype's data.
  None is in the text, a `title`, an accessible name or a link of Plant,
  Capacity or Shift activity. The prompt line is on Line and Station only; the
  pane title on Station only; the task text of a helper conversation on no
  screen.
- **AC-61** With exactly one source failed at 390 px, the band is one line and
  two whole line rows of the plant are above the bar of screens. With windows
  failed, panes, quota and tokens are still live, and each source has its own
  age in the list of the freshness control. (Several failed sources are a
  separate check, AC-79.)

Added in version 3

- **AC-78** The checks for AC-01, AC-03 and AC-04 measure the place of each
  line row in a browser window of the named size, with the seed. Each check is
  run on two examples: a wrong one, where the lines are pushed below the first
  screen or the page is taller than its budget, which must fail; and the
  correct page, which must pass. At 390 px a button, the freshness control and
  the bar of screens are still 44 px high, and the gates and current rows of
  "Needs you" are still on the first screen.
- **AC-79** With two or more sources failed at 390 px, the band is one line
  that names each failed source, at least one whole line row is above the bar
  of screens, and the rows that come from working sources read as in the
  normal state. This check does not stand in for AC-61.
- **AC-80** Every row of "Needs you" has a key of the form `type:source-id`,
  and no two rows share a key. The order is: gates, then the number of
  distinct agents waiting, then group, then newest, then key; two reads of the
  same data give the same order. With the seed at 1280 px the four rows of
  Plant are the four open gates, and the ordinary row "Sent to you" is below
  them in the full list, although it is newer and an agent waits on it. A gate
  with no agent waiting is above a row with two. At 390 px the two rows are
  gates, and the link counts and names the two gates that are not shown.
  Twelve rows with one cause are one group row and move no gate.
- **AC-81** Plant has a part "Unanswered requests" with at most five entries,
  oldest first. Each has sender, arrow, recipient and age, and the sender is a
  link to that agent. Its heading gives the number in all. An agent with a
  registered wait and no open request is not in it, and neither is an agent
  that only holds a delivery. It can be read on Plant without opening a line.
- **AC-82** At 390 by 844 px, without scrolling and above the bar of screens,
  Capacity shows in one frame the agents with a fresh context risk by label
  and, below them, one usage measure: the name of the subscription, "N% used
  of the allowance of this window", the window and the age of the reading. The
  measure is the valid fresh window with the least left. The same holds at
  1280 by 800 px.
- **AC-83** The prototype has one preview for each of: cancel one delivery;
  cancel a wait that the agent owns; read one message; write and replace my
  notice; reply; acknowledge. Each can be reached from the row of its target.
  In a request to eleven agents each recipient has its own delivery ID, and
  the preview of a cancel names that ID, the other deliveries, the group and
  whether this reply counts. The preview of a reply says that the delivery
  stays in the inbox. The preview of an acknowledgement offers the oldest
  only. For an agent in no campaign, for a target that has ended and for a
  target under a lease, the control is shown as unavailable with its reason;
  one pending delivery to an agent in no campaign is in the data to show it.
  No link to the board could mean two questions. No preview sends anything.
- **AC-84** A marked invented string that stands for a secret is put inside
  fields that a route allows: a summary, a task text, a description, a title.
  One such string is an address with a user name. On no screen is any part of
  it in the text, a `title`, an accessible name, a link, an address or the
  browser's storage. The field reads "text withheld", or the row is titled by
  its type and sender. No text is shown with a part masked. The summary and
  the body of a message are two different invented texts, and no screen shows
  one for the other. An unanswered request on Plant shows two labels and an
  age and nothing else. A failed source shows a status word and a reason of
  the fixed list; a marked string in the error of its collector is nowhere.
- **AC-85** With one session ID twice in the data, Plant shows no current
  total and no bar of states, says "Census not valid" and names the check. A
  last good total is shown only with its mark and its time. Write, cancel one
  delivery and cancel a wait are off with the reason. Lines, agents, rows and
  details still open. With a healthy store and a valid head of the inbox,
  reading a message in its scope and acknowledging the oldest delivery stay
  on; with the store failed the acknowledgement is off. With a quota row
  missing instead, the census is valid and no write is off.
- **AC-86** A subscription whose row the usage service does not send stays in
  the list with its agents, and the counts by subscription still equal the
  census. A percent that is signed, below 0, above 100 or not a number reads
  "not known: the reading is not valid" and is never the least left. A reading
  whose reset time, as the provider gives it, has passed is historic and is
  never the least left.
- **AC-87** Each of store, panes, windows, quota and tokens is failed alone
  and then restored alone. On every screen only the parts of that source
  change. A last good value carries "last good" and its time on the value
  itself; it has no amber, no red and no filled bar, and is in no fresh band
  and no count of agents at risk. While one source is failed, the values and
  the ages of the other sources stay as they were last read, also one that was
  read after the failure. Restoring the store does not clear a failed reader.
  Actions with an effect are on only with a snapshot that states a healthy
  store, is of the scope of the actual route and of the present epoch, and has
  an age of at most 10 seconds: a snapshot of the plant on Station, one of the
  right epoch that is older, one with no age, one with no status and one of a
  lost store each leave the actions off.
- **AC-88** A session that is an active member of two active campaigns is
  counted in the one that was created later; with equal times, in the one
  whose name sorts first. Editing the role of either membership does not
  change its line. The other line names it "also in".
- **AC-89** The count of a response group is the members with a counted reply,
  of the admitted members. A member whose delivery was cancelled stays in the
  number of members: "3 of 4 replied, 1 cancelled". A late reply, a duplicate
  reply and a reply that matches no member (another destination, or another
  request) are each named and never counted: an unmatched third reply leaves
  "2 of 3". A reply matches a direct request only by its destination and by
  the request that it names. A direct request is not shown as a group. An open
  group with a member missing is not called stalled.
- **AC-90** Where the data has no dated record of the change, no figure, total
  or entry gives a number for "completed" or "decided": each reads "not
  available", with the cutover where one is set, and never 0. A reply that
  says "done" stays a reply. The key of the states says that "finished" means
  that a turn ended. Plant says which kinds of activity its figure covers.
- **AC-101** The row of each gate shows its handoff as words, without opening
  the row, on Plant and on "Needs you", at 1280 by 800 px and at 390 by 844
  px: "Answer on the board" for a question, "Write your decision to" and the
  label of the agent for a decision. A question row and its detail offer no
  "Reply" and no "Write" to an agent, with or without the ID of the card. With
  the words, a row is as high as a row without them. A control has a target of
  at least 24 by 24 px, and 44 px high at 390 px. With a checked template and
  the ID of the question the words are a link; with no template they are plain
  text that says where to answer, and the row has no link out.
- **AC-102** At 390 by 844 px, without scrolling, Plant and Capacity each show
  the named context risk and one usage figure of a subscription, and each has
  a label that names what it measures: "Context of" and the agent; "Quota of"
  and the account, with the window. No percent on these two frames stands
  without such a word. Before owner decision 1 the second reads "Quota: not
  available".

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
- **AC-63** Shift activity on a seeded store, for the types that have a dated
  source in that slice: the same event read twice gives one entry; the totals
  of 8 hours, 24 hours and 7 days each equal a direct count of their source; a
  type with no dated source has no entry and reads "not available". With the
  transition journal: a completed assignment that was edited later has one
  entry, at the time of its completion, and before the cutover the list says
  "not available" (AC-96).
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
- **AC-67** Every link out is made by the server from a checked template and a
  typed ID, carries no token and sends no referrer (AC-95). A failed source
  shows a fixed status word and a fixed reason, never the text of the error.

Actions: real effect, conflict and retry

- **AC-68** Acknowledge. On the oldest eligible delivery it completes that one
  delivery and its row leaves. On any other row the control is off and says
  which is next. When the head changed, the server answers with a conflict,
  nothing is acknowledged, and the page shows the new head. A delivery under a
  live lease is refused in words. A retry with the same ID completes once. A
  reply acknowledges nothing (AC-94).
- **AC-69** Write, for a campaign member. One event is committed, and the row
  reads "sent, not yet seen" until the agent takes it. A target that is not
  eligible is refused with the reason and nothing is sent. "Replace" is
  refused where a replaced notice is outside a campaign event; so today it
  cannot replace a notice to an agent in no campaign, and that control reads
  "Not available" (AC-72). A retry with the same ID gives one event.
- **AC-70** Cancel one delivery. The control is on one delivery with its own
  ID. The preview names that one recipient, the other deliveries of the event,
  the state of the group and whether this reply counts. The confirmation
  changes exactly one delivery; the others keep their state. When the facts
  changed, the server answers with a conflict and a fresh preview. A delivery
  that has ended, or that a lease holds, shows the control as unavailable with
  the reason. "Cancel pending" is the outcome when a turn took the delivery
  between the preview and the confirmation. A retry reads back the committed
  outcome.
- **AC-71** Cancel a registered wait. It is sent with the owner that the
  page shows. When the owner changed, nothing is cancelled and the page
  shows the wait as it is now. A retry reads back the result.
- **AC-72** Before owner decision 3, for an agent in no campaign: each
  proposed control (write, replace my notice, cancel one delivery, cancel a
  wait) and the reply read "Not available: needs a decision of the owner", and
  the server refuses the operation. "Reply" reads the same for a campaign
  member, on Station and in the detail of a row: it is a proposed operation
  for members too. Both presentations are tested.
- **AC-73** After owner decision 3: write, cancel one delivery and cancel a
  wait pass AC-69 to AC-71 for an agent in no campaign. "Replace" works for a
  notice of the owner to that same session, under the wider rule of the
  decision, and is still refused for any other notice. A reply publishes one
  response that names the request as its cause; the sender no longer waits on
  the owner; the fan-in count rises by one where the owner is a member of the
  response group. The reply does not settle the owner's delivery: its row
  reads "replied, not yet acknowledged" until it is acknowledged in the order
  of the inbox (AC-94). An acknowledgement alone publishes no reply. A reply
  to a request that closed meanwhile is refused. A retry gives one response.

Cost, reconnect, compatibility

- **AC-30** On the seed, 95 of 100 plant reads take at most 250 ms of server
  time.
- **AC-31** With no browser connected the server reads neither the store, nor
  Herdr, nor the transcripts, nor quota, nor tokens.
- **AC-74** The cases of the table in section 6 that need only Plant (no tab,
  one tab, one tab with nothing changing and with every read differing, five
  tabs on Plant, five reconnects) stay under their ceilings for reads,
  database CPU and traffic, in the worst of three minutes. (The cases with
  several scopes are AC-98.)
- **AC-75** Within 5 seconds after the last client of the new screens leaves,
  no query of the page runs. Five reconnects start no second loop. (The
  readers that the present page keeps are AC-92. The refusal of an action
  before a fresh snapshot is AC-99.)
- **AC-76** Until slice 7 the present page stays reachable at an address of
  its own, and both pages pass AC-26 to AC-29. (That the present campaign
  addresses lead to the line screen is AC-100.)
- **AC-77** After owner decision 2: one notice for each push that
  succeeded; a failed or repeated push gives no second entry; the notice
  wakes no agent and is in no prompt and no recall; a browser that only
  looks writes no record.
- **AC-33** Before a slice is reported done, its first screen has been looked
  at on the owner's live data at 1280 px and at 390 px, and its height is
  written in the work item.

Added in version 3

- **AC-91** With 3 and with 30 campaigns in the seeded store, one read of the
  plant (N1, N2, and N9 for the plant) uses the same number of statements, and
  no inner part of a statement runs once for each campaign, agent or row. A
  client that returns after a gap of 10 or of 300 events gets the events after
  its cursor; no snapshot is built for it, and no other client gets one
  because of it. Slice 1 tests this for N1 alone; N2 and N9 are tested in
  slice 2, where they are built.
- **AC-92** While the present page is kept: with only new screens open, no
  reader runs more than 5 seconds after the last client left; with a tab of
  the present page, a reader runs at most 20 seconds after its last request; a
  tab of each kind together run one reader for each source. A tab that is half
  open is found within 30 seconds. After slice 7 the 5 seconds hold for every
  reader.
- **AC-93** With a healthy store that does not change, a tab gets at most 5 KB
  in a minute, a store observation arrives after each read, and the actions
  stay on. With the store failed on the same live connection, the keep-alive
  lines go on, no store observation of a successful read arrives, and within
  10 seconds the actions that need the store are off. With
  every read differing, a scope sends at most one snapshot in 5 seconds. When
  the traffic ceiling would be passed, the stream is marked partial and counts
  the events that it did not send; nothing is left out without the mark. CPU
  is read from the database's counters for the page's own name. The seed holds
  direct, digest and failed attempts in the shares that were read from the
  live store, and the result names those shares.
- **AC-94** After the owner replied to a request, its delivery is still in the
  inbox and can be acknowledged only when it is the oldest eligible one. After
  a retry of an acknowledgement with the same ID, the next delivery is offered
  and can be acknowledged. With the oldest delivery under a live lease, the
  next eligible delivery is offered and can be acknowledged while the lease
  lives; if the server stops at the leased delivery, slice 2 is not done.
- **AC-95** On the seeded store, marked strings that stand for secrets are put
  inside allowed fields. None is in any answer or message of a stream (also
  not in a field that was cut to its length), in the server log, in an
  address, in the browser's storage or in the offline package; the field is
  left out with the code "withheld". No answer and no log line holds the
  message of a collector's error. A configured destination with a user name, a
  password, a query, a fragment, another scheme or another host is refused at
  start, makes no link, and is logged by a fixed code.
- **AC-96** After the cutover of the transition journal: each change of a
  ledger status is one record with its time; two changes of one item are two
  entries; a change at 07:59 and one at 08:01 are in two shifts of 8 hours;
  the totals of 8 hours, 24 hours and 7 days each equal a direct count of the
  journal. A stop and a compaction that happened twice in one session are two
  entries each, where the harness reports the hook.
- **AC-97** The line of members that are not online unfolds into a list of
  label, role and the time last seen. No entry is a link.
- **AC-98** The cases of section 6 with five tabs on distinct scopes and on
  mixed scopes stay under their ceilings. Tested when the screens of those
  scopes exist: Plant, Line, Station and Capacity.
- **AC-99** An action that is sent before a fresh healthy snapshot of the new
  epoch and of the right scope is refused by the server. Tested with the first
  action that exists (acknowledge), and again with each later action.
- **AC-100** The present addresses (`/?campaign=NAME`) lead to the line screen
  of that campaign. Tested when the line screen exists.

## 8. Slices

Each slice is planned as one tracker item under CAIRN-826; which items exist
is in the table at the end of this section. After each slice the owner has
something that works by itself, and every slice before it still holds. The
guards come with the first screen that needs them, not at the end: the list of
fields for the route, the freshness control with the stale rule, the access
rules, and the present page kept reachable.

Each slice passes AC-33. For the screens and the sources that it adds, each
slice also passes the shared criteria: AC-07, AC-08, AC-23, AC-26 to AC-28,
AC-32, AC-37 to AC-40, AC-44, AC-57, AC-58, AC-60, AC-65, AC-67, AC-84, AC-87
and AC-95. A shared criterion is tested with the objects that the slice has.
It is never passed on an empty case: the part of a criterion that needs an
action, a second source or a second scope is tested in the first slice that
has one, as the second table says.

A criterion is given to the first slice that can pass it; no slice is measured
by a part that a later slice builds. A test of an early slice may hold a
seeded state that a later operation would make, such as a request with a
causal reply. That state is data of the test. It is no permission to perform
the later operation: the reply itself is built and tested only in slice 10.

| # | Title | What the owner gets | What to build | Acceptance of its own | Depends on |
| --- | --- | --- | --- | --- | --- |
| 1 | Plant: one true census on one screen | The whole plant on one screen: every agent counted once, by line and by state, with a count that adds up or says what it misses. | The read N1 as batched projections, shared by scope and on demand, with its stream and replay by cursor. The census with stable line IDs, the rule for a session in two campaigns, the state "Census not valid" and the sentence about helper conversations. The top strip with the freshness control, the stale rule and the sources store and panes. The lines with their marks and the block of idle lines. The figures for parts that do not exist yet are not shown. The present page stays at an address of its own, with its readers as they are. Folds in CAIRN-874. | AC-01 to AC-06, AC-24, AC-25, AC-30, AC-31, AC-34, AC-45, AC-62, AC-74 to AC-76, AC-78, AC-85 (the census), AC-88, AC-91 (the read N1 alone), AC-92, AC-93 | CAIRN-874. CAIRN-906 for a complete count; without it the count says so. |
| 2 | Needs you: one list, gates first | What the owner can advance, in one list, with the gates always in sight and old rows folded. Read a message and acknowledge the next delivery. Who has no reply yet, on Plant. | The read N2 as a batched projection, and the read N9 for the subject of a row and for the five oldest from online senders on the plant. Typed keys, gates, current and standing rows, grouping by cause, agents that wait, the order before the cut. The screen with its groups, the detail and the phone dialog. The four rows, the figure and "Unanswered requests" on Plant. Titles that a person can read (CAIRN-894). Message detail with its scope and its disposal. The single acknowledgement, first in, first out. | AC-09 to AC-12, AC-29, AC-35, AC-36, AC-46 to AC-49, AC-66, AC-68, AC-80, AC-81, AC-91 (N2 and N9, and so the criterion in full), AC-94, AC-99, AC-101 | 1. |
| 3 | Line: assignments, gates and agents | Who works on what in a line, and who has no reply yet. | The line screen for a campaign, a project and "no project". The line of words for the assignments, the gates, the agent rows. "Works on" with its source, from the sources that exist when the slice is built (CAIRN-869, CAIRN-892, CAIRN-905, CAIRN-907 each add one). Open requests with fan-in from the response group (N9 for a line), registered waits, the line and list of members that are not online (CAIRN-893). The present campaign addresses lead here. | AC-13 to AC-15, AC-16 (on Line), AC-43, AC-50 to AC-52, AC-89, AC-97, AC-100 | 1. 2 for the read N9. |
| 4 | Station: one screen for one agent | Everything about one agent, in a campaign or not, and the actions that exist today for a campaign member. | The read N3 and the screen (CAIRN-902 for the detail of an agent in no campaign). The pane by its Herdr names (N8). The deliveries of the queue and the waits, each as its own target. Write, replace, cancel one delivery with its preview, cancel a wait, for campaign members. For other agents, ended targets and leased targets the controls read "not available" with the reason. | AC-16 (on Station), AC-17, AC-18 (the words on Station), AC-59, AC-69 to AC-72, AC-83, AC-85 (the writes that are off) | 1. 2 for N9 and the message detail. 3 for "works on". |
| 5 | Capacity: context room | Who is low on context room, by name, and how the rest of the plant stands. | The windows source in the freshness control. Context at risk, the bands, historic and not known (CAIRN-866). The line of the usage measure, which reads "Quota: not available" until slice 8. The figure "Capacity" on Plant, where quota reads "not available". | AC-18 (the count on Capacity), AC-21, AC-41, AC-42, AC-53, AC-61, AC-64 (the windows reader), AC-79, AC-102 (the label of context) | 1. |
| 6 | Shift activity: what happened, from the sources that exist | What was answered, started and handed over in a shift, with honest gaps. | The read N4 with the sources that exist today: replies, starts, handoffs, the owner's writes, and stops and compactions where the hook rows exist. The screen. The figure and the three entries on Plant. "Not available" for completed, decided and landed, each with what it waits for. | AC-22, AC-56, AC-63 (the types that have a source), AC-90 | 1. |
| 6b | Transition journal: completed and decided | What was completed and decided, from the day of the cutover. | One record for each change of a ledger status (a change of the store, proposed). Entries and totals of the types completed and decided. The cutover date on the page. | AC-63 (completed and decided), AC-96 | 6. |
| 7 | Remove the present page | One page instead of two. | Delete the parts listed in section 6, with the route `GET /api/swarm/panes` and its 20 seconds. Update `docs/swarm-view.md` and the browser fixture. Run every criterion of slices 1 to 6 once more on all screens together. | The shared criteria on every screen together; AC-98; AC-76 and the exception of AC-92 end with this slice | 1 to 6. |
| 8 | Quota and tokens on Capacity | What quota is left, for which agents, and how many tokens were used. | The read N5 with two readers, each with its age and status. The usage measure, the quota rows and the token total, with a link to the usage page. The map of N7 and the row "subscription not known". The quota part of the figure "Capacity". | AC-19, AC-20, AC-54, AC-55, AC-64 (a quota window that has reset), AC-82, AC-86, AC-87 with all five sources, AC-102 (the label and the figure of quota) | 5; owner decision 1. |
| 9 | Landing evidence in Shift activity | What landed on trunk. | The landing tool publishes one notice after each push that succeeded (work outside this repository). Entries and a total of type landed. | AC-77 | 6; owner decision 2. |
| 10 | Write, replace, cancel and reply for agents in no campaign | The same actions for every agent, and a reply to a request. | Send, replace my notice, cancel a delivery and cancel a wait for an agent in no campaign (proposed scope); reply to a request (CAIRN-867). | AC-73 | 2 and 4; owner decision 3. |

Slice 2 comes before slices 3 and 4, because it builds the read N9 that they
use. Slices 5 and 6 need only slice 1. Slice 6b can come at any time after
slice 6; slice 7 does not wait for it. Slices 8 to 10 are built only after
their decision. Not a slice: acknowledging many deliveries at once (CAIRN-873,
deferred) and bringing a pane to the front in Herdr (cut).

### Criteria that need more than one slice

A criterion in this table is tested in parts. Each part is tested in the first
slice that has the objects for it.

| Criterion | What it needs | Where each part is tested |
| --- | --- | --- |
| AC-05 | Rows of "Needs you". | Slice 1: by the states of the agents. Slice 2: also by current rows. |
| AC-23, AC-58, AC-99 | An action with an effect. | Slice 1: the control, browsing, no figure changed. Slice 2: with the acknowledgement. Slice 4: with write and the cancellations. |
| AC-16 | "Works on" on two screens. | Slice 3: Line. Slice 4: Station. |
| AC-18 | Station and Capacity. | Slice 4: the words on Station. Slice 5: the count on Capacity. |
| AC-61, AC-79, AC-87 | More than one source of the host. | Slice 1: store and panes, each failed and restored alone. Slice 5: windows; AC-61 and AC-79. Slice 8: quota and tokens; AC-87 with all five. |
| AC-64 | The windows reader and the usage reader. | Slice 5: the age of a fill, the failed reader. Slice 8: a quota window that has reset. |
| AC-91 | The reads N1, N2 and N9. | Slice 1: N1 alone. Slice 2: N2 and N9 for the plant, and the criterion in full. |
| AC-74, AC-98 | More than one scope. | Slice 1: the cases on Plant. Slice 7: distinct and mixed scopes. |
| AC-76, AC-100 | The line screen. | Slice 1: the present page at its own address. Slice 3: the present campaign addresses lead to the line screen. |
| AC-82, AC-102 | The usage reader. | Slice 5: the frame, with the label of context, where the line reads "Quota: not available". Slice 8: the measure with its label. |
| AC-85 | The census and a write. | Slice 1: no current total, browsing. Slice 4: the writes that are off. |
| AC-56, AC-63, AC-90, AC-96 | The transition journal. | Slice 6: "not available" for completed and decided; counts of the other types. Slice 6b: entries and counts after the cutover. |
| AC-84, AC-95 | Each route with a text field. | Each slice, for the routes that it adds. |
| AC-73 | The acknowledgement and the actions of Station. | Slice 10, after slices 2 and 4. |

### Slices and tracker items

No tracker item was made or changed in this repair. "Existing" means that
version 1 of this document or the digest names the item. It was not looked up
again in the tracker, and whether it is a child of CAIRN-826 was not checked.
An existing item is named only for what it is known to cover. "Proposed" means
that no item is known for that scope; the lead decides whether to make one. A
proposed scope is not part of an existing item until the lead says so.

| Slice | Existing items that it covers | Proposed new items |
| --- | --- | --- |
| 1 | CAIRN-826 (parent). CAIRN-874 (the slow read): folded in. CAIRN-906 (helper conversations): needed for a complete count. | Plant census and shared reads. |
| 2 | CAIRN-894 (titles). | Needs you with typed keys, gates, standing fold and agents that wait. The read N9 (requests and replies). "Unanswered requests" on Plant. |
| 3 | CAIRN-893 (members that are not online). CAIRN-869, CAIRN-892, CAIRN-905, CAIRN-907 ("works on"; first used here). | Line screen. Fan-in from the response group. |
| 4 | CAIRN-902 (detail for an agent in no campaign: a read, and no right to write or cancel). | Station screen. Names of panes (N8). The actions of campaign members on Station, each on its own target. |
| 5 | CAIRN-866 (fill not measured). | Capacity: context at risk and bands. |
| 6 | None known. | Shift activity from the sources that exist. |
| 6b | None known. | The transition journal: one record for each change of a ledger status. A change of the store. |
| 7 | None known. | Remove the present page. |
| 8 | None known. | Quota and token readers (N5). Map of subscriptions (N7). |
| 9 | None known. | Landing notice from the landing tool. |
| 10 | CAIRN-867 (reply). | Write, replace my notice, cancel one delivery and cancel a wait for an agent in no campaign. This is not part of CAIRN-902 as it is known. |
| Deferred | CAIRN-873 (acknowledge many at once). | None. |
| Not mapped | CAIRN-890: the lead names it as existing; neither version 1 nor the digest says what it covers. | None. |

## 9. Decisions for the owner

**Answered on 2026-11-30.** The owner answered the five decisions of the
owner package in one line, word for word: "yes on 1 through 5". The five, as
the owner package asked them:

1. The page may read quota and token use from the host's two usage services
   on loopback, read-only, storing nothing. This is decision 1 below. It
   opens slice 8.
2. The landing tool may tell Cairn what landed on trunk, with one notice
   after each push that succeeded. This is decision 2 below. It opens
   slice 9.
3. The owner may write to, cancel for and reply to an agent in no campaign.
   This is decision 3 below. It opens slice 10.
4. Cairn may store one record for each change of a ledger status. The root
   of the campaign asked this as an owner decision, because it is a change
   of the store. It opens slice 6b.
5. Build slices 1 to 7 in this order, after the fix for ended Antigravity
   helper conversations (CAIRN-906).

The text below is the question as the owner read it.

Three decisions. Each opens one later slice; slices 1 to 7 need none. Slice 6b
needs no decision of the owner about the page; it is a change of the store
that the lead plans as its own item.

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
3. **May the owner write to, cancel for, and reply to an agent in no campaign
   from the page?** Today send, replacing a notice and cancel need a campaign,
   and there is no reply (CAIRN-867). CAIRN-902 covers only the detail of such
   an agent, a read. The decision would widen who may be addressed by
   operations that Cairn has: write, replace my own notice, cancel one
   delivery, cancel a wait; and it would add the reply. A reply would not
   settle the owner's delivery; acknowledging stays a step of its own. Until
   then the page shows these controls as not available. Recommended: **yes to
   all.** (Slice 10.)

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
10. Acknowledging many deliveries at once, setting a row aside for some hours,
    and charts of throughput over time: each delivery has its own recovery,
    and the other two need new stored state. The fold does most of the second;
    the others wait for a need.
11. Three smaller things, cut in version 3. A link on the age of the oldest
    row: the list is in its order one step away, and the figure is the link.
    Cancelling a delivery that a turn already holds: the outcome would stay
    pending and the owner could not see it at once; the control says who holds
    it. Counts of "completed" and "decided" from the newest link of a ledger
    item: that link does not date the change. Lost: one click, an early
    cancel, and two numbers that looked exact.

## 11. Open after review

The review closed on 2026-11-29 after three rounds; there is no fourth.
Fourteen reviews: seven pass or pass with findings, and seven fail with ten
blocking findings that the chair upheld.

Glance test on the reviewed candidate (commit 86e14f77): 12 of 12 answers
right, at 1280 by 800 px and at 390 by 844 px together; version 2 had 9 of 12.
These are answers of a model to screenshots, not reading times of a person.

Version 4 corrects nine of the ten findings in this document, and in the
prototype where the prototype had a part. No reviewer checked these
corrections. Each finding is closed only by the acceptance of the slice in the
last column.

| ID | What it is | Status | Slice whose acceptance must close it |
| --- | --- | --- | --- |
| R5-02 | The agents that wait on a row of "Needs you" are not proven to wait on that row: another request to the same agent can count. Groups by bare cause can mix types, and a standing row has no control for its detail. | open | 2 |
| R5-03 | Fan-in: a cancelled admitted member left the denominator, an unmatched reply could be counted, and a direct reply was matched without destination and correlation. | repaired after round 3, not re-checked by a reviewer | 3 (AC-89); the read N9 in 2 |
| R5-09 | A session ID that is there twice also turned off the owner's acknowledgement, which does not depend on the census. | repaired after round 3, not re-checked by a reviewer | 2 (AC-85) |
| R6-06 | An idle stream sent keep-alive lines only, which cannot prove a fresh read of the store, while actions need one. | repaired after round 3, not re-checked by a reviewer | 1 (AC-93) |
| R7-02 | An address with a user name stayed inside an allowed invented text; Plant sent more than two labels and an age for a pair; one text served as summary and as body. | repaired after round 3, not re-checked by a reviewer | 2 for the pairs; each slice for its routes (AC-84, AC-95) |
| R8-R1 | The Station of a campaign member offered "Reply" as an operation of today. It is proposed, for members too. | repaired after round 3, not re-checked by a reviewer | 4 (AC-72); the operation in 10 |
| R9-06 | With one source failed, its values kept filled bars or fresh bands, and a newer value of another source could go back to an older one. | repaired after round 3, not re-checked by a reviewer | 5 (AC-87); all five sources in 8 |
| R9-07 | The guard for actions took the scope of the plant on every route, passed a snapshot with no age or with a lost store, and used 30 seconds where the rule is 10. | repaired after round 3, not re-checked by a reviewer | 2 (AC-87, AC-99); again in 4 |
| R12-R3-01 | The detail of a board question also offered "Reply" or "Write", so the board could stay unanswered. | repaired after round 3, not re-checked by a reviewer | 2 (AC-101) |
| R13-01 | AC-91 was due in slice 1, before the reads N2 and N9 exist; a seeded reply state in an early test could be read as the later reply operation. | repaired after round 3, not re-checked by a reviewer | 2 (AC-91) |

R5-02 stays open on purpose: its repair needs a decision about how a wait is
tied to one row, and that was not made after the review. The rules of section
3 for these rows are as reviewed.

Major findings that the final report lists as open besides the ten:

- Phone, one failed source: with only windows, only panes or only the store
  failed, one whole line row is above the bar of screens, not the two of AC-61
  (R3, R4-12, R11-08).
- The tick for the share of a window that has passed is missing in the
  prototype, and the phone wording of the activity and of its coverage is
  short (R3).
- Identity of history and of a landing, the provider's expiry of a reading,
  and counts that are overfull or capped (R5).
- Attribution of database CPU, the observers and the grace time of the present
  page, and the summed cost of reconnects (R6).
- A census that is not valid can still be labelled current on Capacity (R9).
- AC-61 and AC-87 are placed in slices that do not yet have every source and
  route that they name (R13).
