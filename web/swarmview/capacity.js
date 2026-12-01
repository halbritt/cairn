"use strict";
function factoryCapacityPage({ el, node, set, age }) {
  const used = (n) => (n > 100 ? "over 100% used, as measured" : n + "% used");
  const dated = (at) => {
    const t = node("time", "context-age", age(Date.parse(at)));
    t.dateTime = at;
    return t;
  };
  function measure(target, reading, previous) {
    target.replaceChildren(
      previous ? "Last good context of " : "Context of ",
      agentEntry(reading.agent),
      ": " + used(reading.used) + (reading.used > 100 ? " " : ", measured "),
      dated(reading.at),
      " ago",
    );
  }
  function preview(p) {
    const peak = el("capacity-peak");
    if (p?.highest) measure(peak, p.highest, p.last_good);
    else set(peak, p ? "No fresh context measurement" : "Context not known");
    set(
      el("capacity-counts"),
      p
        ? " · " +
            (p.last_good ? "Current risk not known" : p.risk + " at risk") +
            " · " +
            p.unknown +
            " not known"
        : "",
    );
  }
  function riskRow(r, previous) {
    const row = node("li", "capacity-risk");
    const name = node("a", "", r.agent);
    name.href = "/agent/" + encodeURIComponent(r.agent);
    const reading = node("div", "capacity-reading");
    reading.append(
      previous ? "Last good context of " : "Context of ",
      name,
      ": " + used(r.used) + (r.used > 100 ? " " : ", measured "),
      dated(r.at),
      " ago",
    );
    row.append(reading);
    if (!previous) {
      const meter = node("span", "context-meter");
      meter.setAttribute("role", "img");
      meter.setAttribute("aria-label", used(r.used) + "; risk limit 90% used");
      const fill = node("i");
      fill.style.width = Math.min(100, r.used) + "%";
      meter.append(fill);
      row.append(meter);
    }
    const line = node("a", "", r.line);
    line.href = "/line/" + encodeURIComponent(r.line_id);
    const details = node("small", "capacity-meta");
    details.append(
      line,
      " · " +
        r.state +
        " · " +
        r.compactions +
        (r.partial ? "+" : "") +
        " compactions",
    );
    row.append(details);
    return row;
  }
  // Each group keeps its element, so an update does not close a group that
  // the owner opened.
  const groups = [
    "Under 50% used",
    "50 to under 75% used",
    "75 to under 90% used",
    "90% used or more",
    "Historic: last measured more than 24 h ago",
    "Not known",
  ].map((title, i) => {
    const d = node("details", "capacity-group");
    d.id = "capacity-group-" + i;
    d.append(node("summary", ""), node("ul", ""));
    d.dataset.title = title;
    return d;
  });
  function members(c) {
    const box = el("capacity-members");
    if (!box.children.length) box.append(...groups);
    const all = c.invalid ? [] : c.members || [];
    set(
      el("capacity-members-note"),
      c.invalid
        ? "No agent is listed while the census is not valid."
        : c.last_bands
          ? "The window reader is not live. Every agent is listed as not known, with its last good measurement where there is one."
          : "Each online agent is in one group. Open a group to see its agents and the age of each measurement.",
    );
    groups.forEach((d, i) => {
      const rows = all.filter((m) => m.group === i);
      d.hidden = !rows.length;
      set(d.querySelector("summary"), d.dataset.title + " · " + rows.length);
      d.querySelector("ul").replaceChildren(
        ...rows.map((m) => {
          const li = node("li", "");
          li.append(agentEntry(m.agent));
          if (m.reason) li.append(" · " + m.reason);
          if (m.used != null)
            li.append(
              " · " +
                (m.reason ? "last good " : "") +
                used(m.used) +
                ", measured ",
              dated(m.at),
              " ago",
            );
          return li;
        }),
      );
    });
  }
  let current;
  function source(w, time) {
    if (!current || current.invalid) return;
    const failed = w.status && w.status !== "live";
    const note = el("capacity-note");
    set(
      el("capacity-band-date"),
      failed && w.good
        ? "Last good band counts as of " + time(Date.parse(w.good))
        : "",
    );
    if (failed) {
      set(
        note,
        w.good
          ? "Last good values at " +
              time(Date.parse(w.good)) +
              (w.failed
                ? ", reader failed since " + time(Date.parse(w.failed))
                : "")
          : "Waiting for a readable window measurement.",
      );
    } else if (!current.risks?.length && current.highest) {
      measure(note, current.highest, false);
      note.append(". No agent is at 90% or more by a fresh measurement.");
    } else
      set(
        note,
        current.risks?.length
          ? "Risk limit: 90% used."
          : "No agent is at 90% or more by a fresh measurement.",
      );
  }
  function render(c) {
    current = c;
    const list = el("capacity-risks"),
      more = el("capacity-more");
    const focus = document.activeElement
      .closest(".capacity-risk a")
      ?.getAttribute("href");
    const rows = c.risks || c.previous || [];
    list.replaceChildren(
      ...rows.slice(0, 5).map((r) => riskRow(r, !!c.previous)),
    );
    more.hidden = rows.length <= 5;
    set(
      more.querySelector("summary"),
      rows.length === 6 ? "1 more agent" : rows.length - 5 + " more agents",
    );
    more
      .querySelector("ul")
      .replaceChildren(...rows.slice(5).map((r) => riskRow(r, !!c.previous)));
    if (focus)
      [...el("capacity-screen").querySelectorAll("a")]
        .find((a) => a.getAttribute("href") === focus)
        ?.focus({ preventScroll: true });
    const bands = el("capacity-bands");
    bands.replaceChildren();
    set(el("capacity-census"), c.invalid || c.total + " agents online");
    set(
      el("capacity-reasons"),
      Object.entries(c.reasons || {})
        .map(([reason, n]) => n + " · " + reason)
        .join(" / "),
    );
    if (c.invalid) {
      set(el("capacity-note"), c.invalid);
      return;
    }
    const labels = [
      "Under 50% used",
      "50 to under 75% used",
      "75 to under 90% used",
      "90% used or more",
    ];
    for (let i = 0; i < labels.length; i++) {
      bands.append(
        node("dt", "", labels[i]),
        node(
          "dd",
          "",
          c.bands[i] + (c.last_bands ? " · last good " + c.last_bands[i] : ""),
        ),
      );
    }
    members(c);
    const hist = node("dd", "", c.historic);
    if (c.oldest) hist.append(" · oldest ", dated(c.oldest), " ago");
    bands.append(
      node("dt", "", "Historic"),
      hist,
      node("dt", "", "Not known"),
      node("dd", "", c.unknown),
    );
  }
  return { measure, preview, render, source };
}
