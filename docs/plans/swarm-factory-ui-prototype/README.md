# Prototype: the swarm view as a factory control room

A clickable prototype for [the design](../swarm-factory-ui.md). Open
`index.html` in a browser. It needs no server and no build step, and it makes
no network request.

- **Invented data only.** Every line, agent, task, message, subscription and
  number in `data.js` is made up. Nothing comes from a real system.
- **Screens:** Plant, Needs you, Line, Station (one agent), Capacity and Shift
  log. The address fragment names the screen: `#plant`, `#needs`,
  `#capacity`, `#log`, `#line-NAME`, `#station-agent-N`.
- **States:** the control "Prototype state" in the top strip switches between
  a normal day, nothing to report, connection lost, two sources failed, 100
  agents and no agents online. It is part of the prototype, not of the design.
- **Widths:** made for 1280 px and for 390 px. Below 760 px the four screens
  move to a bar at the bottom.
- **Actions** do nothing. A button says what it would do.

| File | Content |
| --- | --- |
| `index.html` | The frame: top strip, main region, bottom bar. |
| `styles.css` | Colours, type and layout for both widths and both themes. |
| `app.js` | The six screens and the switch of states. |
| `data.js` | The invented plant and its six states. |
