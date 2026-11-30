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
empty, stale, degraded, hundred, none) at 1280x800, 390x844 and 320x568 in the
light theme, and the states normal and hundred in the dark theme. In each
state it opens these screens: `#plant`, `#needs`, `#capacity`, `#shift`, the
old `#log`, the first line by its ID and by its old name, a fourth line, the
first and the last agent, and the first row of "Needs you".

## Result

Last run: 2026-11-29, 19:08 PST.
249 screen measurements, 68 contrast pairs, 0 failures.

| Check | Passed | Failed |
| --- | --- | --- |
| contrast | 68 | 0 |
| no sideways scroll | 249 | 0 |
| census self-check | 249 | 0 |
| no focus stop on a mark | 249 | 0 |
| one h1 | 249 | 0 |
| no shell command text | 249 | 0 |
| no live region at rest | 249 | 0 |
| cut features are gone | 249 | 0 |
| one way to Plant in the strip | 249 | 0 |
| no landed entry | 249 | 0 |
| no prompt line on Plant or in the activity | 48 | 0 |
| target sizes | 249 | 0 |
| 100 agents in 13 lines | 33 | 0 |
| a Plant row opens its own detail | 1 | 0 |
| at most three activity entries on Plant | 1 | 0 |
| old open decision stays current | 3 | 0 |
| standing fold is the same on Plant and Needs | 3 | 0 |
| named context risk with its age in the first view of Capacity | 3 | 0 |
| no price or cost claim | 3 | 0 |
| quota rows and the row for an unknown subscription | 3 | 0 |
| each action opens its own honest preview | 19 | 0 |
| focus returns to the action button | 19 | 0 |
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

## What each check asserts

- **no console or page error**, **no request that is not file://**: once
  for each width and theme, over all states and screens.
- **no sideways scroll**: the document is not wider than the window, and no
  visible element reaches past the left or right edge.
- **census self-check**: the page's own check passes. It asserts: every agent
  is listed once; every agent is in a line that the page lists; the sum of
  the lines, the sum by state and the total are equal; agents by subscription
  plus "not known" give the total, and every named subscription has a quota
  row; the context bands plus historic plus not known give the total; every
  waiter of a row is one distinct online agent.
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
  decision), read and acknowledge (says that only the oldest delivery to you
  can be acknowledged), reply (not available today), cancel one delivery (one
  recipient), cancel a delivery that is final (not possible), the usage page
  (leaves the page). The titles differ, and focus returns to the button. On
  a phone a preview takes the place of the sheet, and Escape returns to the
  row.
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

## Page heights and element counts

Height of the whole page in CSS px; elements inside the main region; focus
stops inside the main region. Light theme. On Plant the number of marks is
the number of agents plus the 5 marks of the legend (80 for 75 agents, 105
for 100 agents).

### Plant

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 1255 | 2140 | 2403 | 340 / 324 | 30 / 28 |
| empty | 800 | 844 | 832 | 87 / 87 | 7 / 7 |
| stale | 1336 | 2301 | 2576 | 340 / 324 | 30 / 28 |
| degraded | 1292 | 2184 | 2375 | 314 / 298 | 30 / 28 |
| hundred | 1395 | 2592 | 2850 | 411 / 395 | 30 / 28 |
| none | 800 | 1222 | 1293 | 101 / 101 | 11 / 11 |

### Needs you

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 895 | 1564 | 1870 | 161 / 161 | 12 / 12 |
| empty | 800 | 844 | 568 | 9 / 9 | 0 / 0 |
| stale | 977 | 1725 | 2044 | 161 / 161 | 12 / 12 |
| degraded | 820 | 1415 | 1693 | 135 / 135 | 9 / 9 |
| hundred | 991 | 1758 | 2076 | 177 / 177 | 14 / 14 |
| none | 800 | 844 | 713 | 81 / 81 | 3 / 3 |

### Capacity

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 1615 | 2902 | 3115 | 196 / 196 | 7 / 7 |
| empty | 1619 | 2792 | 3006 | 187 / 187 | 5 / 5 |
| stale | 1749 | 3115 | 3359 | 197 / 197 | 7 / 7 |
| degraded | 1746 | 3126 | 3451 | 200 / 200 | 7 / 7 |
| hundred | 1615 | 2902 | 3115 | 196 / 196 | 7 / 7 |
| none | 1288 | 2236 | 2405 | 144 / 144 | 1 / 1 |

### Shift activity

| State | 1280x800 | 390x844 | 320x568 | Elements (1280 / 390) | Focus stops (1280 / 390) |
| --- | --- | --- | --- | --- | --- |
| normal | 927 | 2219 | 2441 | 159 / 159 | 31 / 31 |
| empty | 800 | 925 | 1050 | 56 / 56 | 13 / 13 |
| stale | 1009 | 2380 | 2614 | 159 / 159 | 31 / 31 |
| degraded | 970 | 2311 | 2533 | 159 / 159 | 31 / 31 |
| hundred | 927 | 2219 | 2441 | 159 / 159 | 31 / 31 |
| none | 800 | 925 | 1050 | 56 / 56 | 13 / 13 |

### A line and an agent, states normal and hundred

| State | Screen | 1280x800 | 390x844 | 320x568 | Elements (1280) |
| --- | --- | --- | --- | --- | --- |
| normal | `#line-campaign:search-rework` | 1924 | 4078 | 4736 | 312 |
| normal | `#line-project:orchard` | 1928 | 3502 | 3635 | 350 |
| normal | `#station-agent-4101` | 1225 | 2157 | 2310 | 128 |
| normal | `#station-agent-4315` | 800 | 1224 | 1305 | 52 |
| hundred | `#line-campaign:search-rework` | 2031 | 4278 | 4937 | 381 |
| hundred | `#line-project:orchard` | 1928 | 3502 | 3635 | 350 |
| hundred | `#station-agent-4101` | 1225 | 2157 | 2310 | 128 |
| hundred | `#station-agent-4290` | 800 | 1151 | 1194 | 52 |

Height of the degraded banner: 43 px at 1280, 92 px at 390, 92 px at 320.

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
