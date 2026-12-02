"use strict";
function factoryShiftPage({ el, node, set }) {
  const full = location.pathname === "/shift";
  const query = new URLSearchParams(location.search);
  const requestedHours = Number(query.get("hours"));
  const hours =
    full && [8, 24, 168].includes(requestedHours) ? requestedHours : 8;
  const labels = {
    reply: "Replies",
    started: "Started",
    handoff: "Handoffs",
    write: "Owner writes",
    stopped: "Stopped",
    compaction: "Compactions",
  };
  const kind =
    full && Object.hasOwn(labels, query.get("type")) ? query.get("type") : "";
  const entryLabels = {
    reply: "Reply",
    started: "Started",
    handoff: "Handoff",
    write: "Owner write",
    stopped: "Stopped",
    compaction: "Compaction",
  };
  if (full) {
    document.body.classList.add("shift-page");
    set(document.querySelector("h1"), "Shift activity");
    document.title = "Shift activity · Cairn";
    document
      .querySelector("header nav [aria-current]")
      ?.removeAttribute("aria-current");
    for (const a of document.querySelectorAll('nav [href="/shift"]'))
      a.setAttribute("aria-current", "page");
    el("shift-hours").value = String(hours);
    for (const [value, name] of Object.entries(labels))
      el("shift-type").add(new Option(name, value));
    el("shift-type").value = kind;
  }
  const date = (ms, withDate) =>
    new Date(ms).toLocaleString([], {
      ...(withDate ? { month: "short", day: "numeric" } : {}),
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    });
  function period(end) {
    if (!Number.isFinite(end)) return;
    const start = end - hours * 3600000;
    const withDate =
      hours > 8 ||
      new Date(end).toDateString() !== new Date(start).toDateString();
    const words =
      (hours === 168 ? "7 days" : hours + " hours") +
      " · " +
      date(start, withDate) +
      " to " +
      date(end, withDate);
    set(el(full ? "shift-period" : "plant-shift-period"), words);
    if (!full) set(el("preview-period"), words);
  }
  function entry(r) {
    const li = node("li", "shift-entry");
    const stamp = node("time", "shift-clock", date(Date.parse(r.at), true));
    stamp.dateTime = r.at;
    const identity = node("span", "shift-identity");
    identity.append(stamp, " · ", node("strong", "", entryLabels[r.kind]));
    const content = node("span", "shift-content");
    content.append(
      [r.line, r.agent].filter(Boolean).join(" · ") ||
        (r.kind === "stopped" || r.kind === "compaction"
          ? "Hook could not be matched to a unique agent"
          : "Agent not known"),
    );
    if (r.summary) content.append(" · " + r.summary);
    for (const issue of r.issues || []) {
      if (!issue.url) continue;
      const link = node("a", "", issue.name);
      link.href = issue.url;
      content.append(" ", link);
    }
    li.dataset.key = r.key;
    li.append(identity, content);
    return li;
  }
  function rows(list, items) {
    const key = document.activeElement?.closest(".shift-entry")?.dataset.key;
    const href = document.activeElement?.getAttribute("href");
    list.replaceChildren(...items.map(entry));
    if (key && href)
      [...list.querySelectorAll("li")]
        .find((li) => li.dataset.key === key)
        ?.querySelectorAll("a")
        .forEach((a) => {
          if (a.getAttribute("href") === href) a.focus({ preventScroll: true });
        });
  }
  function render(data) {
    if (!data) return;
    const totals = data.totals || {};
    if (!full) {
      set(
        el("plant-shift-counts"),
        (totals.reply || 0) +
          " replies · " +
          (totals.started || 0) +
          " started",
      );
      rows(el("shift-recent"), data.rows || []);
      set(
        el("preview-empty"),
        data.rows?.length ? "" : "No recorded activity in this shift.",
      );
      return;
    }
    el("view").hidden = el("shift-screen").hidden = false;
    const counts = el("shift-totals");
    counts.replaceChildren();
    for (const [type, label] of Object.entries(labels)) {
      const hook = type === "stopped" || type === "compaction";
      counts.append(
        node("dt", "", label),
        node(
          "dd",
          "",
          hook && !totals[type]
            ? "Not available · no reported hook"
            : (totals[type] || 0) + (hook ? " reported" : ""),
        ),
      );
    }
    const total = kind
      ? totals[kind] || 0
      : Object.values(totals).reduce((a, b) => a + b, 0);
    set(
      el("shift-shown"),
      data.rows.length + " of " + total.toLocaleString() + " shown",
    );
    rows(el("shift-rows"), data.rows);
  }
  return { full, hours, kind, period, render };
}
