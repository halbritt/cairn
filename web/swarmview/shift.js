"use strict";
function factoryShiftPage({ el, node, set }) {
  const full = location.pathname === "/shift";
  const query = new URLSearchParams(location.search);
  const requestedHours = Number(query.get("hours"));
  const hours =
    full && [8, 24, 168].includes(requestedHours) ? requestedHours : 8;
  const labels = {
    completed: "Completed",
    decided: "Decided",
    landed: "Landed",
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
    completed: "Completed",
    decided: "Decided",
    landed: "Landed",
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
  // Completed and decided are dated by the ledger's transition journal, landed
  // by the landing tool's notices. Each counts only from its first record
  // (data.since); before it, and without it, the type is "not available",
  // never 0.
  const dated = {
    completed: "no journal record yet",
    decided: "no journal record yet",
    landed: "no landing notice yet",
  };
  let latest = null,
    start = NaN;
  function since(type) {
    const at = Date.parse(latest?.since?.[type]);
    return Number.isFinite(at) ? at : NaN;
  }
  // The total of one dated type, or why it has none.
  function datedTotal(type, totals) {
    const from = since(type);
    if (!Number.isFinite(from)) return "Not available · " + dated[type];
    const n = (totals[type] || 0).toLocaleString();
    return Number.isFinite(start) && from > start
      ? n + " since " + date(from, true)
      : n;
  }
  const names = (types) =>
    types.length > 1
      ? types.slice(0, -1).join(", ") + " and " + types.at(-1)
      : types[0];
  // The rest of Plant's figure: the dated types, each with its count from
  // its cutover, or "not available".
  function datedFigure() {
    const totals = latest.totals || {};
    const groups = new Map();
    for (const type of Object.keys(dated)) {
      const from = since(type);
      const key = !Number.isFinite(from)
        ? "none"
        : Number.isFinite(start) && from <= start
          ? "all"
          : String(from);
      groups.set(key, [...(groups.get(key) || []), type]);
    }
    return [...groups]
      .map(([key, types]) => {
        if (key === "none") return names(types) + ": not available";
        const counts = types
          .map((t) => (totals[t] || 0).toLocaleString() + " " + t)
          .join(" · ");
        const from = Number(key);
        const today =
          new Date(from).toDateString() === new Date().toDateString();
        return key === "all"
          ? counts
          : counts + " since " + date(from, !today);
      })
      .join(" · ");
  }
  // One line that names every dated type with a gap in this period.
  function gaps() {
    const groups = new Map();
    for (const type of Object.keys(dated)) {
      const from = since(type);
      if (Number.isFinite(from) && Number.isFinite(start) && from <= start)
        continue;
      const words = Number.isFinite(from)
        ? "not available before " + date(from, true)
        : "not available";
      groups.set(words, [...(groups.get(words) || []), labels[type]]);
    }
    return [...groups]
      .map(([words, types]) => {
        const list = names(types);
        return list[0] + list.slice(1).toLowerCase() + ": " + words;
      })
      .join(". ");
  }
  function showGaps() {
    if (!latest) return;
    const words = gaps();
    if (full) {
      set(el("shift-before"), words ? words + "." : "");
      const totals = latest.totals || {};
      for (const type of Object.keys(dated)) {
        const dd = el("shift-total-" + type);
        if (dd) set(dd, datedTotal(type, totals));
      }
      return;
    }
    set(el("plant-shift-gaps"), datedFigure());
    set(el("preview-gaps"), words ? words + "." : "");
  }
  function period(end) {
    if (!Number.isFinite(end)) return;
    start = end - hours * 3600000;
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
    showGaps();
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
    latest = data;
    const totals = data.totals || {};
    if (!full) {
      set(
        el("plant-shift-counts"),
        (totals.reply || 0) +
          " replies · " +
          (totals.started || 0) +
          " started",
      );
      showGaps();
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
      const dd = node(
        "dd",
        "",
        Object.hasOwn(dated, type)
          ? datedTotal(type, totals)
          : hook && !totals[type]
            ? "Not available · no reported hook"
            : (totals[type] || 0) + (hook ? " reported" : ""),
      );
      dd.id = "shift-total-" + type;
      counts.append(node("dt", "", label), dd);
    }
    const total = kind
      ? totals[kind] || 0
      : Object.values(totals).reduce((a, b) => a + b, 0);
    set(
      el("shift-shown"),
      data.rows.length + " of " + total.toLocaleString() + " shown",
    );
    rows(el("shift-rows"), data.rows);
    showGaps();
  }
  return { full, hours, kind, period, render };
}
