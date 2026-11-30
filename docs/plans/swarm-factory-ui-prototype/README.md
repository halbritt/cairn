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
  counted in the campaign that was created later (equal times: the name that
  sorts first) and named as "also in" the other. A role edit does not change
  this.
- **States:** the control "Prototype state" in the top strip switches between
  a normal day, nothing to report, connection lost, three sources failed,
  one source failed, 100 agents (exactly 100 agents in 13 lines) and no
  agents online. It is part of the prototype, not of the design. A test sets
  it with `window.SFUsetState(name)`; the names are `normal`, `empty`,
  `stale`, `degraded`, `isolated`, `hundred` and `none`.
- **Test hooks:** `SFUfail(source)` and `SFUrecover(source)` let one of the
  five sources (`store`, `panes`, `windows`, `quota`, `tokens`) fail or come
  back while the others keep what they had. `SFUsnapshot(object)` sets the
  last snapshot (epoch, scope, age, healthy). `SFUmutate(function)` changes
  the data and draws the page again. `SFUbreak()` makes the census fail.
- **Widths:** made for 1280 px, 390 px and 320 px. Below 760 px the four
  screens move to a bar at the bottom, and the detail of a row opens as a
  sheet. The sheet is a dialog: focus moves in, stays in, and goes back to
  the row when the sheet closes.
- **Census self-check.** On every render the page checks its own counts: the
  sum of the lines, the sum by state and the total must be equal, and the
  agents by subscription plus "not known" must give the total. If a count is
  wrong, the page shows a red banner and writes an error to the console.
- **Plant, first view.** At 1280 by 800 the first view holds eight whole
  line rows; at 390 by 844 it holds two above the bottom bar. On a phone a
  line row shows at most 10 marks and "+N". Below the lines Plant lists the
  five oldest directed requests that have no reply yet.
- **Handoff words.** On Plant the row of a question or decision says where
  you answer it: "Answer on the board", or "Write your decision to
  agent-N". The row opens the detail, which has the action. An outside
  address is built only in the preview, from a fixed template.
- **Two labelled figures.** The Capacity tile of Plant says "Quota of
  ACCOUNT, this window: N% used" and "Context of agent-N: N% used", so
  that a context figure is not read as usage. On a phone the tile "Needs
  you" gives its place to them; the heading below has the same counts.
- **Needs you.** Each row has a typed key (`type:source-id`). Open questions
  and decisions for you come first; then the rows with the most distinct
  agents waiting, then the group, then the newest. Plant shows four rows on
  a desktop and two on a phone, and names the gates that it does not show.
- **Actions** send nothing. Each action opens its own preview: cancel one
  delivery (with its own ID, its group and its siblings), cancel a wait
  that an agent owns, read one message on purpose, write or replace my
  notice, reply, and acknowledge (first in, first out). A preview says what
  the action would do, or that it is not available: for an agent in no
  campaign (owner decision 3), for a delivery under a lease, for a final
  delivery. A reply does not acknowledge the delivery to you. Actions with
  an effect are on only with a readable store and a snapshot that says the
  store is healthy, is of the scope of the open route and of the stream,
  and is at most 10 s old. Actions that depend on which agent is which
  (write, cancel, reply) also need counts that add up; reading one message
  and acknowledging do not. In the state "connection lost" a button of the
  prototype lets that snapshot arrive.
- **Summary and body.** A delivery row shows a short summary. The body of
  a message is another text; it is shown only when you open that one
  message, and a summary never stands in for it.
- **Failures.** Each source fails and comes back apart from the others. A
  failed source keeps its last good values with their age; they raise no
  colour. The reason is one of a fixed list of codes. A percentage outside
  0 to 100 is shown as "not known". When the census fails, the page shows
  no current total.
- **Privacy.** `data.js` holds synthetic sentinels (`SFU-SENTINEL-...`) in
  places where a real system could hold a secret. `app.js` runs a
  projection before it draws: fields that are not allowed are dropped (the
  task text of a helper conversation, raw collector messages, links from
  the data); a text that carries a secret-like value is left out whole and
  the row says "Text withheld". Outside destinations are text in a preview,
  built from a fixed template and a checked reference. In the product this
  projection belongs on the server.
- **Shift activity** keeps four things apart: a finished turn, a settled
  decision, a completed assignment and a verified landing. Completions and
  decisions need the transition journal; where it has no dated record the
  page says "not available". Landings are not available.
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

## What changed in the repair of round 2

- New state `isolated` (one source failed) beside `degraded` (three).
- Plant is more compact: the total and the state bar share the first cell,
  the tiles are short on a phone, and a line row is one or two text lines.
- "Needs you" is one ordered list in two parts: questions and decisions for
  you, then the other rows. The three groups Answer, Unblock and Look at
  are now only a rank in the order.
- A final delivery has no cancel button. The twelve failed deliveries of
  the state `hundred` each have their own delivery ID.
- The task text of a helper conversation is gone from the agent screen.

## What was cut in the repair of round 1

- The table "Hands" per model and the dot plot of single agents. Capacity
  now names the agents at risk and counts the others in bands.
- The five flow boxes of a line. One line of words gives the assignments by
  status.
- Links on single marks. The line name is the link; a line lists its agents.
- "Show in Herdr". The page shows the readable name of the pane only.
- Every "landed" entry and count. The page has no evidence of a landing.
- The toast. No action ends in the same short message as another.
