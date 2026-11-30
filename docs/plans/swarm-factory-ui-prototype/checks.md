# Checks of the prototype

Measured on 2026-11-29 with Chromium through Playwright, on the invented
data of `data.js`. These are checks of a static prototype. They say nothing
about a server, about cost, or about a person who uses the page.

## How to run

From this folder:

```
uv run --project ~/git/uipass --frozen python check_prototype.py
```

- `--shots DIR` saves screenshots in DIR. Keep DIR outside the repository.
- `--json FILE` writes every measured number to FILE.
- The exit code is 0 only when every check passes.

The script opens `index.html` by `file://`. It runs every state (normal,
empty, stale, degraded, isolated, hundred, none) at 1280x800, 390x844 and
320x568 in the light theme, and the states normal and hundred in the dark
theme. In each state it opens these screens: `#plant`, `#needs`, `#capacity`,
`#shift`, the old `#log`, the first line by its ID and by its old name, a
fourth line, the first and the last agent, and the first row of "Needs you".

## Result

Last run: 2026-11-29, 20:42 PST.
282 screen measurements, 68 contrast pairs, 0 failures.

| Check | Passed | Failed |
| --- | --- | --- |
| contrast | 68 | 0 |
| no sideways scroll | 282 | 0 |
| census self-check | 282 | 0 |
| no focus stop on a mark | 282 | 0 |
| one h1 | 282 | 0 |
| no shell command text | 282 | 0 |
| no live region at rest | 282 | 0 |
| cut features are gone | 282 | 0 |
| one way to Plant in the strip | 282 | 0 |
| sentinel: no secret-like value reaches the page, its title, an attribute or a link | 282 | 0 |
| no link leaves the page: outside destinations are template text in a preview | 282 | 0 |
| no landed entry | 282 | 0 |
| no prompt line on Plant or in the activity | 54 | 0 |
| target sizes | 282 | 0 |
| 100 agents in 13 lines | 33 | 0 |
| a Plant row opens its own detail | 1 | 0 |
| at most three activity entries on Plant | 1 | 0 |
| old open decision stays current | 3 | 0 |
| standing fold is the same on Plant and Needs | 3 | 0 |
| named context risk with its age in the first view of Capacity | 3 | 0 |
| no price or cost claim | 3 | 0 |
| quota rows and the row for an unknown subscription | 3 | 0 |
| each action opens its own honest preview | 22 | 0 |
| focus returns to the action button | 22 | 0 |
| previews of different actions differ | 3 | 0 |
| focus stays on a filter after the re-render | 3 | 0 |
| totals are independent of the visible list | 3 | 0 |
| scroll stays after a re-render | 3 | 0 |
| going back returns to the place that was left | 3 | 0 |
| the skip link moves focus to the content and keeps the screen | 3 | 0 |
| Escape closes the sources and returns focus | 3 | 0 |
| owner gates stay first in a long list of gates | 3 | 0 |
| repeated causes are one row and owner questions come first | 3 | 0 |
| stale: actions are off with the reason | 3 | 0 |
| stale: browsing works | 3 | 0 |
| actions come back with the first fresh snapshot | 3 | 0 |
| degraded: tokens stay readable and failed sources keep their last good age | 3 | 0 |
| degraded banner is short | 3 | 0 |
| the census self-check fails loudly | 3 | 0 |
| the self-check banner goes away | 3 | 0 |
| Plant geometry: eight whole line rows at 1280x800 | 3 | 0 |
| Plant geometry: the first two lines show a name and their states, and a gate row is in view | 6 | 0 |
| isolated failure: the one failed source is named in the first view | 2 | 0 |
| Plant geometry: the measurement fails on a wrong example | 2 | 0 |
| Plant geometry: the measurement passes again on the correct example | 2 | 0 |
| degraded: each of the three failed sources is named in the first view and a line row stays in view | 2 | 0 |
| Capacity: the named fresh risk and one scoped usage figure are in the unscrolled view | 3 | 0 |
| invalid or expired percentages show 'not known' and are never the lowest | 3 | 0 |
| an out-of-range context percentage shows 'not known' | 3 | 0 |
| ADD-Q3: the handoff words of the first gate are visible in the unscrolled Plant frame | 4 | 0 |
| ADD-Q6: the same two labels are on the desktop Plant | 2 | 0 |
| Needs you: every row has a typed key, and no key is used twice | 3 | 0 |
| Needs you: gates first, then waiters, group, newest, key | 3 | 0 |
| Needs you: the ordinary row n3 is below the gates, and n7 with two waiters is above it | 3 | 0 |
| Needs you: the list on the screen has the same order as the data | 3 | 0 |
| Needs you: two readings of one source are one row | 3 | 0 |
| Needs you: the desktop fixture shows four gates | 1 | 0 |
| Plant: the oldest unanswered requests, five at most, with direction, age and a link to the sender | 3 | 0 |
| deliveries: every recipient has its own delivery ID | 3 | 0 |
| previews submit nothing | 48 | 0 |
| preview: cancel one delivery names its ID, its group, its siblings and whether its reply counts | 3 | 0 |
| preview: a leased target is shown as unavailable with the reason | 3 | 0 |
| preview: an agent in no campaign is shown as unavailable with the reason | 6 | 0 |
| a final delivery offers no cancel and says why | 3 | 0 |
| an unavailable operation says so on its button, before it is opened | 3 | 0 |
| preview: cancel a wait that the agent owns | 3 | 0 |
| preview: read one message on purpose | 3 | 0 |
| preview: write and replace my notice | 3 | 0 |
| R8-R1: Reply is 'needs an owner decision' on the screen of a campaign member and of an agent in no campaign | 3 | 0 |
| preview: FIFO acknowledge keeps the next eligible item reachable under a lease or a retry | 3 | 0 |
| preview: the board target is exact, or the page says that it is not known | 3 | 0 |
| sentinel: the raw data carries the sentinels, and the projection carries none | 3 | 0 |
| sentinel: a field with a secret-like value is left out whole, also in a message that is read on purpose | 3 | 0 |
| sentinel: the row says that its text is withheld, and nothing is masked in place | 3 | 0 |
| Station shows no task text of a helper conversation | 3 | 0 |
| each source fails apart on every screen, with a fixed reason and no raw message | 15 | 0 |
| each source recovers apart: one that comes back does not clear another | 15 | 0 |
| failed sources show fixed reason codes only | 3 | 0 |
| last good values carry their age and raise no alarm | 3 | 0 |
| R9-07: the snapshot guard refuses a snapshot of the scope of Plant on the screen of an agent | 3 | 0 |
| R9-07: the snapshot guard refuses no age | 3 | 0 |
| R9-07: the snapshot guard refuses an age that is not a number | 3 | 0 |
| R9-07: the snapshot guard refuses a negative age | 3 | 0 |
| R9-07: the snapshot guard refuses 11 s old, over the 10 s limit | 3 | 0 |
| R9-07: the snapshot guard refuses no word on the store | 3 | 0 |
| R9-07: the snapshot guard refuses store not healthy in the snapshot | 3 | 0 |
| R9-07: the snapshot guard refuses no epoch | 3 | 0 |
| R9-07: the snapshot guard refuses no scope | 3 | 0 |
| R9-07: a snapshot that is exactly 10 s old, healthy, of this route and of this epoch passes | 3 | 0 |
| R9-07: a store whose status is lost never passes, also with a good snapshot | 3 | 0 |
| R9-07: the limit is 10 s and the scope is the scope of the route that is open | 3 | 0 |
| only a fresh healthy snapshot of the same scope and epoch turns dependent actions on | 15 | 0 |
| a recovered store does not clear the failure of another source | 3 | 0 |
| a failed census shows no current total and turns the dependent writes off; browsing stays | 3 | 0 |
| R5-09: with a duplicate census ID, a healthy store and a valid FIFO head, the read and the acknowledgement stay on | 3 | 0 |
| R5-09: a failed store turns the acknowledgement off | 3 | 0 |
| a known account binding stays when the service gives no quota row | 3 | 0 |
| membership order: the campaign that was created later, equal times by name, never by a role edit | 3 | 0 |
| fan-in counts admitted members and counted replies, and names late, duplicate and wrong-destination replies | 3 | 0 |
| R5-03: a reply that does not match leaves 2 of 3, and a cancelled member stays in the count | 3 | 0 |
| R5-03: a direct reply settles its request only with the right destination and the right request | 3 | 0 |
| Shift activity keeps turn, decision, completion and verified landing apart | 3 | 0 |
| Shift activity shows 'not available' where no dated source exists | 3 | 0 |
| the period and the type filter of Shift activity survive a reload | 3 | 0 |
| R7-02: no invented text carries an address with a user name, and such a text is withheld whole | 3 | 0 |
| R7-02: an unanswered pair on Plant is two labels and an age, with no other identifier | 6 | 0 |
| R7-02: every message has a body that is not its summary, and no body is on a screen outside an opened message | 3 | 0 |
| R7-02: the detail text of a row of Needs you is not on a screen outside its opened detail | 3 | 0 |
| R7-02: the opened message shows its body, and a summary never stands in for a body | 3 | 0 |
| R12-R3-01: the detail of a board question has one way to answer, on the board | 3 | 0 |
| R9-06: with the context reader failed, no bar is filled and no band looks fresh | 3 | 0 |
| R9-06: a source that fails or comes back does not change the value of another source (the token total stays 501) | 3 | 0 |
| no console or page error | 6 | 0 |
| no request that is not file:// | 6 | 0 |
| phone sheet is a dialog | 2 | 0 |
| Tab is trapped in the sheet | 2 | 0 |
| Escape closes the sheet and focus returns to the row | 2 | 0 |
| Close button closes the sheet and focus returns to the row | 2 | 0 |
| phone link names the omitted current rows | 2 | 0 |
| no activity preview on a phone | 2 | 0 |
| focus is never under the strip or the bottom bar | 12 | 0 |
| phone line shows a current agent and its task on the first screen | 2 | 0 |
| on a phone a preview replaces the sheet and Escape returns to the row | 2 | 0 |
| Plant geometry: two whole line rows above the bottom bar at 390x844 | 3 | 0 |
| Plant geometry: phone page at most 2,500 px with 100 agents in 13 lines | 1 | 0 |
| ADD-Q6: context risk and quota are labelled apart in the unscrolled phone frame of Plant | 2 | 0 |
| ADD-Q6: context risk and quota are labelled apart in the unscrolled phone frame of Capacity | 1 | 0 |
| Needs you: a phone counts and names the gates that it does not show | 2 | 0 |

## What each check asserts

- **no console or page error**, **no request that is not file://**: once
  for each width and theme, over all states and screens.
- **no sideways scroll**: the document is not wider than the window, and no
  visible element reaches past the left or right edge.
- **census self-check**: the page's own check passes. It asserts: every agent
  is listed once; every agent is in a line that the page lists; the sum of the
  lines, the sum by state and the total are equal; agents by subscription plus
  "not known" give the total (an account with no quota row keeps its agents in
  a row of its own); the context bands plus historic plus not known give the
  total; every waiter of a row is one distinct online agent.
- **100 agents in 13 lines**: in the state "hundred" the census has exactly
  100 agents and 13 lines, on every screen and width.
- **the census self-check fails loudly**: the test hook `SFUbreak()` lists one
  agent twice. The page then shows a red banner with the reason and writes
  an error to the console. That one error is expected and is the only one.
- **no focus stop on a mark**: no mark is a link, has a tab stop or a role.
  A Tab walk through six screens on each phone width also never stops on a
  mark.
- **phone sheet is a dialog**, **Tab is trapped**, **Escape closes**, **Close
  button closes**: on 390 and 320 px a row opens the sheet; it has the role
  dialog, a label and `aria-modal`; focus is inside; the page behind is
  inert; 9 Tab and 5 Shift+Tab presses stay inside; Escape or Close hides it
  and focus is on the row again.
- **focus is never under the strip or the bottom bar**: up to 140 Tab presses
  on Plant, Needs you, a line, an agent, Capacity and Shift activity, on both
  phone widths.
- **target sizes**: every visible link, button, select and summary is at
  least 24 by 24 px; on a phone every button and select is at least 44 px
  high.
- **one h1**, **no live region at rest**, **one way to Plant in the strip**,
  **cut features are gone** (no flow boxes, dot plot, Hands table, toast or
  "Show in Herdr"), **no landed entry**, **no shell command text**, **no
  prompt line on Plant or in the activity**.
- **each action opens its own honest preview**: write to a campaign member
  (says "next turn"), write to an agent in no campaign (says it needs an owner
  decision), acknowledge (says that only the oldest delivery to you can be
  acknowledged), reply to an agent in no campaign (not available today), reply
  to a campaign member (needs an owner decision), cancel one delivery (one
  recipient), the usage page (leaves the page). The titles differ, and focus
  returns to the button. On a phone a preview takes the place of the sheet,
  and Escape returns to the row.
- **focus stays on a filter**, **scroll stays after a re-render**, **going
  back returns to the place that was left**, **the skip link** moves focus
  to the content and does not change the screen.
- **totals are independent of the visible list**: with 24 hours chosen the
  list has 12 entries, and the total and the chip "All" show the whole count.
- **old open decision stays current**: the decision that is 26 hours old and
  has no waiter is a current row. **standing fold**: Plant and Needs you name
  the same number of standing rows.
- **owner gates stay first**: in the state "hundred" the line search-rework
  has 16 open gates; the 2 that wait for you are the first rows, and the
  heading counts them. **repeated causes are one row**: 12 failed deliveries
  with one cause are one row, and the questions for the owner come first.
- **stale**: buttons with an effect are disabled, the reason is on the page,
  and a link still opens another screen. **actions come back with the first
  fresh snapshot**: the prototype button in the banner lets that snapshot
  arrive; then the banner and the reason are gone and the buttons work.
- **degraded**: the token total is still shown, failed sources show their
  last good reading with its age, and the banner stays short.

## Round 2: what the added checks assert

Test hooks of the page, used only by the checks: `SFUfail(source)` and
`SFUrecover(source)` let one source fail or come back; `SFUsnapshot(object)`
sets the last snapshot; `SFUmutate(function)` changes the data of the page
and draws it again; `SFUneeds()` gives the ordered rows of "Needs you";
`SFU.home(memberships, created)` is the membership rule; `SFU.build(state)`
gives the raw data before the projection.

- **Plant geometry: eight whole line rows at 1280x800** and **two whole line
  rows above the bottom bar at 390x844**: in the states hundred, normal and
  isolated the script counts the line rows that are whole between the top
  strip and the bottom bar (or the window edge) with no scrolling.
- **the first two lines show a name and their states, and a gate row is in
  view**: the first two whole rows have a line name and the count of agents
  by state; at least one question or decision for the owner is above the
  bar.
- **phone page at most 2,500 px with 100 agents in 13 lines**: 390x844.
- **the measurement fails on a wrong example**, **passes again on the
  correct example**: the script adds the spacing of the first repair as a
  style (tall rows of "Needs you", tall line rows, more space). The same
  measurement must then fail. The style is removed and it must pass.
- **isolated failure**: the state "One source failed" (quota). The failed
  source is named in the first view, and the geometry above holds.
  **degraded**: the three failed sources are named in the first view and at
  least one line row stays in view. These are two separate checks.
- **Capacity: the named fresh risk and one scoped usage figure are in the
  unscrolled view**: agent-4107 with the age of its measurement, and below
  it the window with the least left: account, "91% used of the allowance of
  this window", the window, the age of the reading. All three widths.
- **invalid or expired percentages**: 104% and -3% from the quota service,
  and 131% and -4% of context, show "not known". A reading from before the
  reset of its window is "not a current reading". None is the lowest value.
- **Needs you: every row has a typed key** (`type:source-id`), used once.
  **gates first, then waiters, group, newest, key**: the script sorts the
  rows itself and compares; in the state hundred the first four rows are
  the four gates n1, n2, n14, n13. **n3 is below the gates, and n7 is above
  n3**. **the list on the screen has the same order**. **two readings of one
  source are one row**. **the desktop fixture shows four gates** on Plant.
  **a phone counts and names the gates that it does not show**.
- **Plant: the oldest unanswered requests**: five rows of seven, oldest
  first (2 h 10), each with the sender as a link, an arrow and the
  recipient; no text of a request; the note says that this is not the list
  of registered waits.
- **deliveries: every recipient has its own delivery ID**: no ID is used
  twice; the 12 rows of failed deliveries name 14 deliveries, and each one
  is addressed to the agent of its row.
- **previews**: cancel one delivery (ID, group rg-24, the two siblings, "does
  not change them", whether its reply counts); a leased delivery, an agent in
  no campaign (delivery and wait) and a final delivery are unavailable with
  the reason, and a final delivery has no cancel button; an unavailable
  operation says so on its button; cancel a wait that the agent owns; read one
  message on purpose (one delivery, 2,000 characters at most, no
  acknowledgement; the body is its own text, not the summary of the row);
  write and replace my notice (d-28); a reply is not available today (R8-R1);
  FIFO acknowledge: the oldest delivery is under a lease while an
  acknowledgement is tried again, and the one button is on the next eligible
  delivery, d-11; the board target is exact (q-31), or the preview says that
  the question is not known. **previews submit nothing**: no preview has an
  enabled button that sends.
- **sentinel**: `data.js` puts the marker SFU-SENTINEL into a helper task, a
  task text, a message, a diagnostic field, a tracker reference, a link of the
  data and the raw message of a collector. The raw data has at least 7 of
  them. The projected data has none. No screen has one in its HTML, its title,
  an attribute, a link, the address or the browser storage, also not in a
  message that is read on purpose. The row says "Text withheld"; nothing is
  masked in place.
- **Station shows no task text of a helper conversation**.
- **no link leaves the page**: every link is a fragment. An outside
  destination is text in a preview, built from a template and a checked
  reference.
- **each source fails apart on every screen**: for store, panes, context,
  quota and tokens, on six screens: only that source is named as failed,
  the reason is from the fixed list, the raw message is absent, and writes
  are off only when the store failed. **each source recovers apart**: with
  two failed sources, the one that comes back does not clear the other.
  **fixed reason codes only**: an unknown code shows "failed, no further
  detail".
- **last good values carry their age and raise no alarm**: with quota,
  context and tokens failed, Capacity and Plant show no amber, no red and
  no filled quota bar, and each value says "last good" with its age.
- **only a fresh healthy snapshot of the same scope and epoch turns
  dependent actions on**: on the screen of an agent, a snapshot of another
  scope, an old one, a failed one and one of an older stream keep the write
  button off and give the reason; links still work; the right one (scope
  of this route, this epoch, 2 s old, store healthy) turns it on.
- **a recovered store does not clear the failure of another source**.
- **a failed census shows no current total and turns the dependent writes off;
  browsing stays**: write, cancel, wait cancel and reply are off. **a known
  account binding stays when the service gives no quota row**: the census
  still adds up.
- **membership order**: the campaign that was created later wins, whatever
  the time of joining or the last role edit; equal times: the name that
  sorts first.
- **fan-in**: "2 of 3", "3 of 4" and "1 of 2 replied" are counted by the
  script from the admitted members and the replies, and the page names the
  duplicate, the late and the wrong-destination reply.
- **Shift activity keeps turn, decision, completion and verified landing
  apart**; **shows "not available" where no dated source exists**: for all
  7 days (the journal starts later), and for every period when the journal
  is taken away.

- **ADD-Q3: the handoff words of the first gate are visible in the
  unscrolled Plant frame**: at 1280x800 and 390x844, states normal and
  hundred. The row of the first gate says "Answer on the board"; a decision
  says "Write your decision to agent-N" ("Write to agent-N" on a phone).
  The words are whole, not cut, inside the first view; the row keeps its
  height (at most 34 px on a desktop, 64 px on a phone); a row that is not
  a gate has no such words; no link of the rows leaves the page.
- **ADD-Q6: context risk and quota are labelled apart in the unscrolled
  phone frame of Plant**, **... of Capacity**, **the same two labels are on
  the desktop Plant**: "Context of agent-4107: 92% used" and "Quota of
  agy-a, this window: 91% used" on Plant; "Context: 92% used" in the row of
  agent-4107 and "Quota of agy-a: 91% used of the allowance of this window"
  on Capacity. Both are whole and inside the first view at 390x844.
- **the period and the type filter of Shift activity survive a reload**:
  they are kept in the session storage; they hold nothing private.

## Close-out after review round 3: what the added checks assert

- **R5-09**: the hook SFUbreak() lists one agent twice. Write is off. With
  a healthy store, **the read and the acknowledgement stay on**, the note
  says so, and the acknowledge preview still has its one button on the
  FIFO head d-11. Then the store fails: **a failed store turns the
  acknowledgement off**, and the read as well.
- **R7-02, no address with a user name**: the raw data of all seven states
  has no text of the form name@host and no address with a user name. The
  projection withholds such a text whole; a plain host name stays.
- **R7-02, an unanswered pair on Plant is two labels and an age**: each of
  the five rows is "agent-N → agent-N or you" and an age. No delivery ID.
- **R7-02, summary and body**: every message of the fixture has a body
  that is another text than its summary. No body is in the HTML of twelve
  screens. No detail text of a row of "Needs you" is on Plant, on the list
  of Needs you, on a line or on an agent screen. The opened message d-28
  shows its body and not its summary; a message with no body says "The
  body is not in what the page has read" and does not show the summary.
- **R12-R3-01**: the detail of the board question n1 has one action, the
  board, and the words "Answer on the board."; no Reply and no Write. For
  n14, whose number on the board is not known, the words are "Answer on
  the board at home." and the page gives no link. A decision (n2) keeps
  its one action, write.
- **R9-06, no filled bar**: with the context reader failed, Capacity, a
  line, an agent and Plant have no filled context bar, no filled gauge, no
  filled band and no red figure; Capacity says "last good readings", "last
  known" and "not fresh", and no longer "fresh".
- **R9-06, the token total stays 501**: the test sets the token total to
  501, one quota value to 61 and one context value to 38. Then each of the
  five sources fails and comes back in turn. After each step all three
  values are unchanged, and Capacity shows 501.
- **R9-07**: on the screen of agent-4101 the guard refuses: a snapshot of
  the scope of Plant; no age; an age that is not a number; a negative age;
  11 s (the limit is 10 s); no word on the store; a store that is not
  healthy in the snapshot; no epoch; no scope. Write and acknowledge are
  off in each case. A snapshot that is exactly 10 s old, healthy, of this
  route and of this epoch passes. A store whose status is "lost" never
  passes. The limit in the data is 10 s, and the scope follows the route
  (`station:agent-4101`, `line:campaign:billing-export`).

- **R5-03**: the group rg-03 reads "3 of 4 replied · 1 of 4 cancelled":
  the member whose request was cancelled stays in the count. A third reply
  to rg-05 that does not name the request, and one to the wrong
  destination, leave "2 of 3"; a cancelled member stays in the count and
  its reply is not counted. A direct reply settles its request only when
  the recipient of the request sent it to the sender and it names that
  request: three wrong replies leave 7 open requests, the right one 6.
- **R8-R1**: on the screen of a campaign member (agent-4114) and of an
  agent in no campaign (agent-4131) the Reply button says "not available:
  needs an owner decision", and its preview says so and has no Send.

Not repaired in the prototype at the close: R5-02 (needs a design).
R5-03 and R8-R1 change first views of the normal state: the fan-in
figures on the screen of agent-4101 and on the line search-rework, and
the Reply button on the screens of agent-4101, agent-4114 and agent-4131.

## Plant geometry: the wrong and the correct example

Whole line rows in the first view, and the height of the whole page.

| Example | State | Window | Whole line rows | Page height |
| --- | --- | --- | --- | --- |
| correct | hundred | 1280x800 | 9 | 1515 |
| correct | normal | 1280x800 | 8 | 1382 |
| correct | isolated | 1280x800 | 8 | 1421 |
| wrong | hundred | 1280x800 | 0 | 4161 |
| three sources failed | degraded | 1280x800 | 6 | 1390 |
| correct | hundred | 390x844 | 2 | 1737 |
| correct | normal | 390x844 | 2 | 1513 |
| correct | isolated | 390x844 | 2 | 1565 |
| wrong | hundred | 390x844 | 0 | 3796 |
| three sources failed | degraded | 390x844 | 1 | 1595 |

The limits are 8 rows at 1280x800, 2 rows at 390x844 and 2,500 px for the
phone page with 100 agents. At 320x568 no line row is in the first view;
that width has no such limit.

Capacity, first view: the row of the context risk ends at 196 px and the usage
figure at 287 px of 800 at 1280x800; at 332 and 460 of 786 at 390x844; at 332
and 460 of 510 at 320x568.

## Page heights and element counts

Height of the whole page in CSS px; elements inside the main region; focus
stops inside the main region. Light theme. On Plant the number of marks is
the number of agents plus the 5 marks of the legend (80 for 75 agents, 105
for 100 agents).

### Plant

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 1382 | 1513 | 1699 | 396 / 370 | 39 / 38 |
| empty | 800 | 844 | 634 | 90 / 90 | 7 / 7 |
| stale | 1464 | 1647 | 1845 | 396 / 370 | 39 / 38 |
| degraded | 1390 | 1595 | 1727 | 371 / 345 | 39 / 38 |
| isolated | 1421 | 1565 | 1769 | 397 / 371 | 39 / 38 |
| hundred | 1515 | 1737 | 1879 | 467 / 439 | 39 / 39 |
| none | 800 | 844 | 799 | 108 / 108 | 11 / 11 |

### Needs you

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 943 | 1628 | 1935 | 168 / 168 | 12 / 12 |
| empty | 800 | 844 | 568 | 9 / 9 | 0 / 0 |
| stale | 1025 | 1762 | 2080 | 168 / 168 | 12 / 12 |
| degraded | 908 | 1521 | 1815 | 143 / 143 | 9 / 9 |
| isolated | 982 | 1680 | 2004 | 168 / 168 | 12 / 12 |
| hundred | 1067 | 1845 | 2163 | 186 / 186 | 14 / 14 |
| none | 800 | 844 | 843 | 87 / 87 | 3 / 3 |

### Capacity

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 1801 | 3376 | 3675 | 231 / 231 | 7 / 7 |
| empty | 1790 | 3266 | 3582 | 224 / 224 | 5 / 5 |
| stale | 1935 | 3562 | 3891 | 232 / 232 | 7 / 7 |
| degraded | 1923 | 3613 | 4091 | 224 / 224 | 7 / 7 |
| isolated | 1882 | 3562 | 3994 | 226 / 226 | 7 / 7 |
| hundred | 1801 | 3376 | 3675 | 231 / 231 | 7 / 7 |
| none | 1459 | 2710 | 2964 | 179 / 179 | 1 / 1 |

### Shift activity

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 1060 | 2491 | 2729 | 167 / 167 | 31 / 31 |
| empty | 800 | 1222 | 1381 | 65 / 65 | 14 / 14 |
| stale | 1142 | 2625 | 2874 | 167 / 167 | 31 / 31 |
| degraded | 1103 | 2584 | 2822 | 167 / 167 | 31 / 31 |
| isolated | 1099 | 2542 | 2798 | 167 / 167 | 31 / 31 |
| hundred | 1060 | 2491 | 2729 | 167 / 167 | 31 / 31 |
| none | 800 | 1222 | 1381 | 65 / 65 | 14 / 14 |

### A line and an agent, states normal and hundred

| State | Screen | 1280x800 | 390x844 | 320x568 | Elements (1280) |
| --- | --- | --- | --- | --- | --- |
| normal | `#line-campaign:search-rework` | 2016 | 4276 | 5121 | 338 |
| normal | `#line-project:orchard` | 2078 | 3773 | 3904 | 368 |
| normal | `#station-agent-4101` | 1373 | 2346 | 2604 | 145 |
| normal | `#station-agent-4315` | 800 | 1236 | 1316 | 53 |
| hundred | `#line-campaign:search-rework` | 2123 | 4476 | 5321 | 407 |
| hundred | `#line-project:orchard` | 2078 | 3773 | 3904 | 368 |
| hundred | `#station-agent-4101` | 1373 | 2346 | 2604 | 145 |
| hundred | `#station-agent-4290` | 800 | 1163 | 1206 | 53 |

Height of the degraded banner: 43 px at 1280, 94 px at 390, 94 px at 320.

## Contrast

Computed by the script from the colour tokens in `styles.css`, with the WCAG 2
formula. Text needs 4.5 to 1. Outlines of marks, bars and controls and the
focus ring need 3 to 1.

| Theme | Kind | Pair | Ratio | Needed |
| --- | --- | --- | --- | --- |
| light | text | ink on bg | 15.02 | 4.5 |
| light | text | ink on surface | 17.20 | 4.5 |
| light | text | ink-2 on bg | 7.16 | 4.5 |
| light | text | ink-2 on surface | 8.19 | 4.5 |
| light | text | ink-3 on bg | 5.24 | 4.5 |
| light | text | ink-3 on surface | 6.00 | 4.5 |
| light | text | amber on bg | 4.90 | 4.5 |
| light | text | amber on surface | 5.61 | 4.5 |
| light | text | amber on amber-bg | 5.15 | 4.5 |
| light | text | red on bg | 5.46 | 4.5 |
| light | text | red on surface | 6.25 | 4.5 |
| light | text | red on red-bg | 5.37 | 4.5 |
| light | text | ink on amber-bg | 15.80 | 4.5 |
| light | text | ink on red-bg | 14.77 | 4.5 |
| light | text | ink-2 on sunken | 6.52 | 4.5 |
| light | text | bg on ink | 15.02 | 4.5 |
| light | text | strip-ink on strip | 15.02 | 4.5 |
| light | text | strip-amber on strip | 9.27 | 4.5 |
| light | outline | rule-2 on bg | 3.17 | 3.0 |
| light | outline | rule-2 on surface | 3.63 | 3.0 |
| light | outline | ink-3 on sunken | 4.78 | 3.0 |
| light | outline | amber-fill on bg | 3.33 | 3.0 |
| light | outline | amber-fill on surface | 3.81 | 3.0 |
| light | outline | amber-fill on amber-bg | 3.50 | 3.0 |
| light | outline | red-fill on bg | 4.45 | 3.0 |
| light | outline | red-fill on surface | 5.09 | 3.0 |
| light | outline | red-fill on red-bg | 4.37 | 3.0 |
| light | outline | focus on bg | 5.09 | 3.0 |
| light | outline | focus on surface | 5.83 | 3.0 |
| light | outline | strip-focus on strip | 9.91 | 3.0 |
| light | outline | ink-3 on bg | 5.24 | 3.0 |
| light | outline | ink-2 on bg | 7.16 | 3.0 |
| light | outline | ink on bg | 15.02 | 3.0 |
| light | text | badge text on strip-amber | 9.58 | 4.5 |
| dark | text | ink on bg | 15.72 | 4.5 |
| dark | text | ink on surface | 14.45 | 4.5 |
| dark | text | ink-2 on bg | 10.03 | 4.5 |
| dark | text | ink-2 on surface | 9.22 | 4.5 |
| dark | text | ink-3 on bg | 6.06 | 4.5 |
| dark | text | ink-3 on surface | 5.57 | 4.5 |
| dark | text | amber on bg | 9.61 | 4.5 |
| dark | text | amber on surface | 8.84 | 4.5 |
| dark | text | amber on amber-bg | 7.61 | 4.5 |
| dark | text | red on bg | 7.33 | 4.5 |
| dark | text | red on surface | 6.74 | 4.5 |
| dark | text | red on red-bg | 6.43 | 4.5 |
| dark | text | ink on amber-bg | 12.44 | 4.5 |
| dark | text | ink on red-bg | 13.79 | 4.5 |
| dark | text | ink-2 on sunken | 10.48 | 4.5 |
| dark | text | bg on ink | 15.72 | 4.5 |
| dark | text | strip-ink on strip | 16.83 | 4.5 |
| dark | text | strip-amber on strip | 10.29 | 4.5 |
| dark | outline | rule-2 on bg | 3.94 | 3.0 |
| dark | outline | rule-2 on surface | 3.62 | 3.0 |
| dark | outline | ink-3 on sunken | 6.33 | 3.0 |
| dark | outline | amber-fill on bg | 8.36 | 3.0 |
| dark | outline | amber-fill on surface | 7.68 | 3.0 |
| dark | outline | amber-fill on amber-bg | 6.61 | 3.0 |
| dark | outline | red-fill on bg | 4.73 | 3.0 |
| dark | outline | red-fill on surface | 4.34 | 3.0 |
| dark | outline | red-fill on red-bg | 4.15 | 3.0 |
| dark | outline | focus on bg | 8.48 | 3.0 |
| dark | outline | focus on surface | 7.80 | 3.0 |
| dark | outline | strip-focus on strip | 11.00 | 3.0 |
| dark | outline | ink-3 on bg | 6.06 | 3.0 |
| dark | outline | ink-2 on bg | 10.03 | 3.0 |
| dark | outline | ink on bg | 15.72 | 3.0 |
| dark | text | badge text on strip-amber | 9.58 | 4.5 |

The light amber fill changed from #e2930f to #b86e00: the old one had less
than 3 to 1 against the page and against the amber background. A disabled
button keeps full-strength text (ink-2 on sunken) and has a dashed outline,
so it stays readable and is still seen as off.

## What these checks do not show

- No screen reader was run. The checks read roles, labels and focus only.
- Colours are computed from the tokens, not sampled from pixels. A colour
  that is mixed in the strip (the inactive tabs) is not in the table.
- The checks do not measure a person: no reading time and no error rate.
- Nothing here measures a server, a stream or a cost. Those need the later
  implementation.
- The projection, the reason codes and the link templates run in the page
  here. In the product they run on the server, before anything is sent.
- The previews show what an action would do. No action is sent, so no
  retry, lease or cancel was run against a real queue.
- The sentinels are invented markers. The check finds text that looks like
  a secret by a short list of patterns; it is not a secret scanner.
