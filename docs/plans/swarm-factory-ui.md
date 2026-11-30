# Swarm view as a factory control room

Status: **skeleton, 2026-11-29 18:30 PST.** Sections 1 and 2 are a first
version. Sections 3 to 10 hold notes and are written after the research digest.
Work: CAIRN-826. Campaign: `swarm-factory-ui`. This is a design. It builds
nothing.

The owner runs 50 to 100 coding agents and opened the swarm view twice. The
verdicts, word for word: "wow, that swarm view is shit." and "the UI is not
great and should reflect a good software factory UI." This document says what
the page becomes: the control room of a software factory. The
[prototype](swarm-factory-ui-prototype/index.html) shows it with invented data.
When the two disagree, the prototype shows the intent and this document is
corrected.

The boundary of [decision 0022](../decisions/0022-kernel-boundary-and-swarm-view.md)
holds: Herdr manages sessions, Plane tracks work, Cairn stores and delivers and
does not act. No agent's prompt grows because the page exists.

## 1. Principles and the factory model

### What the owner asks

The page answers six questions, in this order of urgency:

1. What can I advance? (what needs the owner)
2. Who works on what?
3. Who waits on whom?
4. Who is low on context room?
5. What landed?
6. What does it cost, and what capacity is left?

The owner reads on a desktop and on a phone, writes short prompts, and follows
links. A row never asks the owner to copy a command.

### Principles

1. **The plant comes first.** The first screen counts every online session, in
   a campaign or not. A campaign is one line of the plant, not a separate page
   with its own totals.
2. **Quiet when normal.** The page is grey and black. Colour means that
   something is abnormal: amber for "needs you", red for "stopped". A plant
   with no trouble shows no colour.
3. **Trouble sorts to the top.** Every list puts what is stuck or waits on the
   owner first, then what works, then what is idle. Idle and old things are
   counted and folded.
4. **One row, one line of text, one action.** A row says what, where, since
   when and how many wait behind it. Its action is a link or a button.
5. **Every signal can be acted on.** A row is in "Needs you" only when the
   owner can do something about it. A log entry or an agent's own note is
   never a call on the owner.
6. **The page says what it does not know.** A value that is old, missing or
   unreadable is drawn as such, with its age or its reason. It is never drawn
   as zero or as "fine".
7. **Dense, and the same on a phone.** One hundred stations fit on the first
   screen at 1280 px. At 390 px the same parts stack in the same order.
8. **Read first.** The page reads the store and the host. It writes only when
   the owner uses an action, and each action is an operation Cairn already
   has.

### The factory model

Each factory term names an object that exists today.

| Factory term | Real object | Where it lives |
| --- | --- | --- |
| Plant | The collection: every online session of every project on the host. | `agent_session` rows that are online. |
| Line | A group of stations with one purpose. A campaign is a line. Sessions in no campaign form one line for each project that they report. | `agent_team_campaign` and its members; else `agent_session.metadata.project`. |
| Station | One agent session: `agent-N`, its harness and model, its pane. | `agent_session`; the Herdr pane, read live. |
| Station state | Working, needs you, stalled, finished, idle, offline. | Herdr `agent_status`; the session's own state; the findings `pending_starved` and `hold_stalled`; `owner_turn_required`. |
| Work in progress | What a station holds now: a leased request, an open assignment, the task that it reported. | Leased `agent_delivery` rows; open `campaign_ledger_item` rows of kind assignment; task text or prompt line. |
| Flow of a line | Its assignments by status: planned, dispatched, in progress, review, completed. | `campaign_ledger_item` of kind assignment. A project line has none. |
| Queue | Work that waits for a station: pending deliveries, with the age of the oldest. | Pending `agent_delivery` rows. |
| Who waits on whom | A registered wait of one station on another. | `agent_wait` and its dependency event. |
| Quality gate | A point where work stops until someone decides: an open decision, a blocker, a hold, a checkpoint, a handoff that is due. | `campaign_ledger_item` of kind decision, blocker and hold; `agent_overdue_checkpoint`; the handoff check. |
| Andon | A call for help. The list "Needs you" is the andon board: each row is a stop that the owner can clear. | The twelve row types of "What needs the owner" in [swarm view](../swarm-view.md). |
| Capacity | What is left to work with: quota of each subscription, context room of each station, idle stations. | Quota: a new read (section 3). Context room: the transcript reader. Idle: station state. |
| Shift log | What happened in the shift: what landed, what was completed, answered, started and stopped. | `agent_event` envelopes; ledger items that reached completed; landings on trunk: a new read (section 3). |
| Shift | A window of time on the log: since local midnight, the last 24 hours or the last 7 days. | A choice on the page. Nothing is stored. |

Words that the page uses for the owner are the plain ones: "Needs you", not
"andon"; "Agents" may stay beside "stations" where it reads better. The
factory terms name the parts in this document and in the navigation.

## 2. Screens

Six screens, one address each. Every screen has the same top strip.

| Screen | Address | Question it answers |
| --- | --- | --- |
| Plant | `/` | What is the plant doing? Where is it stuck? |
| Needs you | `/needs` | What can I advance? |
| Line | `/line/NAME` | Who works on what in this line? Who waits on whom? |
| Station | `/station/agent-N` | What is this agent doing, holding and waiting for? |
| Capacity | `/capacity` | What does it cost? What is left? Who is low on context room? |
| Shift log | `/log` | What landed? What happened? |

### Top strip (every screen)

One line, fixed to the top. At 1280 px: the name of the plant; the four
screens Plant, Needs you (with its count), Capacity and Shift log; one mark
for freshness ("live, read 2 s ago"). The mark turns amber and names the
source when one source is old or failed. At 390 px the strip holds the name
and the mark; the four screens are a bar at the bottom of the screen.

### Plant

First screen at 1280 by 800 px, top to bottom:

1. **The plant now** (one band, about 110 px). Left: one bar that splits all
   online stations by state, with the numbers below it: working, needs you,
   stalled, finished, idle. Right: three figures. "Needs you" with the age of
   the oldest row and the number of stations that wait behind the rows.
   "Capacity" with the lowest quota that is left and the number of stations
   that are low on context room. "Landed in this shift" with the number of
   completed items.
2. **Needs you** (at most four rows, about 40 px each). The four rows with the
   most stations waiting, then the oldest. One line each: what, line, station,
   age, action. A link leads to the full list. When nothing waits, this is one
   quiet line.
3. **Lines** (the rest of the screen, about ten rows of 40 px). One row for
   each line, trouble first: name; one small mark for each station, drawn by
   state (the floor map); counts of working, needs you and idle; the queue
   (pending items and the age of the oldest); the lowest context room; the
   last activity. A mark leads to its station, the name to the line.

Below the first screen: the newest entries of the shift log.

First screen at 390 by 844 px: the top strip; the bar of states with its
numbers on two lines; the three figures side by side as small tiles; two rows
of "Needs you"; the first lines, each as a block of two lines (name and
counts, then the marks); the bar of screens at the bottom.

### Needs you

First screen at 1280 px: a count line ("7 need you, 3 stations wait behind
them; 60 older than 7 days are folded"). Then the rows in three groups by
what the owner does: **Answer** (a question, a request to the owner, a
decision), **Unblock** (a pane that waits for the owner's turn, an
escalation), **Look at** (a stalled station, failed deliveries, a wait that
timed out, a missed checkpoint, work in a stopped station's inbox, a handoff
that is due). A row opens beside the list at 1280 px and as a sheet from the
bottom at 390 px: the detail, the stations that wait, and the action.

### Line

First screen at 1280 px: the header (name, purpose in one line, root, age);
the flow strip of the line (assignments by status) with its open gates; then
the stations, one row each of about 44 px, trouble first: state, label and
role, what it works on, what it holds, its queue, whom it waits on, context
room. Twelve stations fit. Stations that are not online are one folded line.
Below: who waits on whom as a list of pairs; the message flow in its own
pane.

At 390 px each station is a block of three lines.

A project line has no campaign record. Its screen shows the stations and the
messages and says once that no assignments, gates or roles are recorded.

### Station

First screen at 1280 px, two columns. Left: what it works on, with the source
of that text named; what it holds; its queue with ages; whom it waits on and
who waits on it. Right: context room (fill, window, compactions, when
measured); harness, model, pane, line and role; started. Below: its newest
messages. Actions: send a note or a request.

### Capacity

First screen at 1280 px, three bands. **Quota**: one row for each
subscription, a bar for each window with what is left and when it resets, and
the stations that use it. **Context room**: every station as one mark on a
scale from 0 to 100%, then the stations at 90% or more as rows; stations
whose fill is unknown are counted with the reason. **Hands**: stations by
state for each harness and model, so that idle capacity can be seen.

### Shift log

First screen at 1280 px: the choice of shift; one line of counts (landed,
completed, answered, started, stopped); then the entries, newest first, one
line each: time, line, station, what happened, a link. A filter by type.

## 3. Element trace

*Notes.* Every element of section 2 gets one row: the element, the read that
supplies it today, or the named new read. New reads so far:

- `plant`: totals and lines over every online session, campaign members
  included, in one read. Replaces the landing read and its cost (CAIRN-874).
- `quota`: the quota observations of the host's usage service, read on
  loopback. Nothing is stored. An owner decision.
- `landings`: the commits that reached trunk in the shift, read from local
  git. Nothing is stored. An owner decision.

## 4. States

*Notes.* Normal; empty (stations, and nothing to report); stale (the store
read is old or the connection is lost); degraded (one source failed: Herdr,
the transcript reader, quota); 100 agents; no agents. Each state for each
screen, with the words on the page.

## 5. Operator actions

*Notes.* Existing: open an event, send a request or a notice, supersede the
owner's own notice, acknowledge the owner's delivery, cancel one delivery
with a preview, cancel a wait. No action copies a command. Candidates that
change the boundary are owner decisions: focus a pane, reply to a request.

## 6. Privacy, performance, deletions

*Notes.* Privacy: which text may be on which screen; no record body without a
click; no third-party request; nothing private in an address or a title.
Performance: time of the plant read, bytes, page height at 100 stations, the
cost of an open page. Deletions: the five figures that count only sessions
outside campaigns; the copy control for a focus command and the folded
command lines; four ages in the header; UUID titles; generated ledger counts
as "Working on"; a row for each stopped member.

## 7. Acceptance criteria

*Notes.* Each criterion is a check that a browser test or a server test can
run on a seeded store.

## 8. Slices

*Notes.* Vertical slices under CAIRN-826, each with title, what to build,
acceptance and dependencies: the plant read and screen; Needs you; line;
station; capacity; shift log; freshness and degraded states; removal of the
old page.

## 9. Decisions for the owner

*Notes.* At most five, each with a recommended answer.

## 10. What we rejected and why

*Notes.* Ten lines.
