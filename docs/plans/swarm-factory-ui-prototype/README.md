# Prototype: the swarm view as a factory control room

A clickable prototype for [the design](../swarm-factory-ui.md). Open
`index.html` in a browser. It needs no server and no build step, and it makes
no network request.

- **Invented data only.** Every line, agent, task, message, subscription,
  date and number in `data.js` is made up. Nothing comes from a real system.
- **Screens:** Plant, Needs you, Line, Station (one agent), Capacity and
  Shift activity. The address fragment names the screen: `#plant`, `#needs`,
  `#needs-ROW` (one row selected), `#capacity`, `#shift`, `#line-ID`,
  `#station-agent-N`. The old fragments `#log` and `#line-NAME` still work.
- **Lines** have stable IDs: `campaign:NAME`, `project:NAME` and
  `no-project`. An agent is in exactly one line. An agent in two campaigns is
  counted in the newer one and named as "also in" the other.
- **States:** the control "Prototype state" in the top strip switches between
  a normal day, nothing to report, connection lost, three sources failed, 100
  agents (exactly 100 agents in 13 lines) and no agents online. It is part of
  the prototype, not of the design. A test sets it with
  `window.SFUsetState(name)`; the names are `normal`, `empty`, `stale`,
  `degraded`, `hundred` and `none`.
- **Widths:** made for 1280 px, 390 px and 320 px. Below 760 px the four
  screens move to a bar at the bottom, and the detail of a row opens as a
  sheet. The sheet is a dialog: focus moves in, stays in, and goes back to
  the row when the sheet closes.
- **Census self-check.** On every render the page checks its own counts: the
  sum of the lines, the sum by state and the total must be equal, and the
  agents by subscription plus "not known" must give the total. If a count is
  wrong, the page shows a red banner and writes an error to the console.
- **Actions** send nothing. Each action opens its own preview, which says
  what the action would do, or that it is not available today and needs an
  owner decision. When the page is not live, actions with an effect are off
  and the page says why. In the state "connection lost" a button of the
  prototype lets the first fresh snapshot arrive, and the actions come back.
- **Marks** are a picture. They are not links. The name of a line is the
  link, and the text next to the marks says the same as the picture.

| File | Content |
| --- | --- |
| `index.html` | The frame: top strip, main region, bottom bar, dialog. |
| `styles.css` | Colours, type and layout for three widths and both themes. |
| `app.js` | The six screens, the dialog, the self-check, the states. |
| `data.js` | The invented plant, its census rule and its six states. |
| `check_prototype.py` | The checks, run with Chromium through Playwright. |
| `checks.md` | What the checks assert and what they measured. |

## Checks

```
uv run --project ~/git/uipass --frozen python check_prototype.py
```

See [checks.md](checks.md) for the list of checks and the measured results.

## What was cut in the repair of round 1

- The table "Hands" per model and the dot plot of single agents. Capacity
  now names the agents at risk and counts the others in bands.
- The five flow boxes of a line. One line of words gives the assignments by
  status.
- Links on single marks. The line name is the link; a line lists its agents.
- "Show in Herdr". The page shows the readable name of the pane only.
- Every "landed" entry and count. The page has no evidence of a landing.
- The toast. No action ends in the same short message as another.
