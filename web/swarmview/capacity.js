"use strict";
function factoryCapacityPage({ el, node, set, age, time, until }) {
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
        ? // With a failed reader every agent is not known: the count adds nothing.
          p.last_good
          ? " · risk not known"
          : " · " + p.risk + " at risk · " + p.unknown + " not known"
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
        (r.compactions_unknown
          ? "compactions unknown"
          : r.compactions + (r.partial ? "+" : "") + " compactions") +
        (r.assumed ? " · window size assumed" : ""),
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
    if (c.quota && c.tokens) hostParts(c);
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
  // Quota and tokens are two sources of their own. A reader that is not live
  // gives a last good reading: it is said in words on the value, with no bar
  // and no mark for a low window.
  const clock = (at) => time(Date.parse(at));
  function sourceState(src) {
    if (!src || src.status === "waiting") return "waiting for the first read";
    if (src.status === "live") return "live";
    if (src.status === "not set up") return "not set up on this server";
    const since = src.failed ? " since " + clock(src.failed) : "";
    return src.status === "old"
      ? "old, no new reading" + since
      : "not readable" + since + (src.reason ? " (" + src.reason + ")" : "");
  }
  const sourceWords = (name, src) => name + ": " + sourceState(src);
  const windowName = (w) => w || "a window that the service does not name";
  function quotaMeasure(target, q, long) {
    const src = q?.source,
      least = q?.least;
    const live = src?.status === "live";
    // Plant has one line for the measure. With a reader that is not live it
    // says only that, and since when; Capacity has the last good reading.
    if (!least || (!long && !live)) {
      set(
        target,
        live
          ? "Quota: no current and valid reading"
          : sourceWords(
              "Quota",
              long || !src ? src : { ...src, reason: "" },
            ),
      );
      return;
    }
    const figure = node("b", live && least.low ? "low" : "", least.used + "% used");
    // On a phone Plant gives the quota measure one line; a long subscription
    // name is shortened there with an ellipsis and stays whole in the text.
    const name = node("span", "quota-name", least.name);
    if (!long) name.title = least.name;
    const parts = [
      "Quota of ",
      name,
      ", " +
        (least.window || (long ? windowName() : "a window with no name")) +
        ": ",
      live ? "" : "last good reading ",
      figure,
    ];
    if (long) {
      parts.push(
        " of the allowance of this window, read ",
        dated(least.at),
        " ago",
      );
      if (live && least.low) parts.push(" · low: under 15% left");
    } else if (live && least.low) parts.push(", low");
    if (!live) parts.push(" · " + sourceState(src));
    target.replaceChildren(...parts);
    if (!long) fitQuotaName(target);
  }
  // CAIRN-942: where Plant gives the quota measure one line (a phone), the
  // name alone gives way, by exactly the width that the line lacks.
  let quotaObserver = null;
  function fitQuotaName(target) {
    // A hidden or resized figure is fitted again when its width changes.
    if (!quotaObserver && typeof ResizeObserver === "function") {
      quotaObserver = new ResizeObserver(() => fitQuotaName(target));
      quotaObserver.observe(target);
    }
    const name = target.querySelector(".quota-name");
    if (!name) return;
    name.style.maxWidth = "";
    const over = target.scrollWidth - target.clientWidth;
    if (over > 0)
      name.style.maxWidth = Math.max(32, name.offsetWidth - over - 1) + "px";
  }
  function agentFold(labels, invalid) {
    if (invalid) return node("span", "quota-agents", "agents not counted");
    if (!labels.length) return node("span", "quota-agents", "no agent online");
    const d = node("details", "quota-agents");
    d.append(
      node(
        "summary",
        "",
        labels.length + (labels.length === 1 ? " agent" : " agents") + " online",
      ),
    );
    const list = node("span", "");
    labels.forEach((label, i) => {
      if (i) list.append(", ");
      list.append(agentEntry(label));
    });
    d.append(list);
    return d;
  }
  function resetWords(w) {
    if (!w.resets) return [", the service gives no time of reset"];
    const t = node("time", "until", until(Date.parse(w.resets)));
    t.dateTime = w.resets;
    return [", resets ", t];
  }
  function windowRow(w, row) {
    const box = node("div", "quota-window");
    const name = windowName(w.window);
    const text = node("div", "");
    const covers = node(
      "small",
      "",
      w.covers
        ? "covers " + w.covers
        : "the service does not say what this window covers",
    );
    if (w.state === "invalid" || w.state === "none") {
      text.append(
        name +
          ": not known: " +
          (w.state === "invalid"
            ? "the reading is not valid"
            : "the service reports no value"),
      );
      box.append(text, covers);
      return box;
    }
    const numbers = w.window
      ? w.used + "% used, " + w.left + "% left of the " + w.window
      : w.left + "% left of " + name + ", " + w.used + "% used";
    const read = [", read ", dated(row.at), " ago"];
    if (w.state === "fresh") {
      const figure = node("b", w.low ? "low" : "", numbers);
      text.append(figure, ...resetWords(w), ...read);
      const meter = node("span", "quota-meter" + (w.low ? " low" : ""));
      meter.setAttribute("role", "img");
      const passed =
        w.passed == null ? "" : w.passed + "% of the window has passed";
      meter.setAttribute(
        "aria-label",
        w.used + "% used; limit: 15% left" + (passed ? "; " + passed : ""),
      );
      const fill = node("i");
      fill.style.width = w.used + "%";
      meter.append(fill);
      if (passed) {
        const tick = node("u");
        tick.style.left = w.passed + "%";
        meter.append(tick);
      }
      box.append(
        text,
        meter,
        node(
          "small",
          "quota-limit",
          (w.low ? "low · " : "") +
            "limit: 15% left" +
            (passed ? " · time: " + passed : ""),
        ),
        covers,
      );
      return box;
    }
    if (w.state === "historic") {
      text.append(
        name +
          ": historic, its window has reset since this reading: " +
          w.used +
          "% used, " +
          w.left +
          "% left",
        ...read,
      );
    } else text.append("last reading: " + numbers, ...read);
    box.append(text, covers);
    return box;
  }
  function quotaRows(c) {
    const q = c.quota,
      box = el("quota-rows");
    // A row is known by where its name comes from and by the name.
    const open = new Set(
      [...box.querySelectorAll("details[open]")].map(
        (d) => d.closest("li").dataset.row,
      ),
    );
    const focus = document.activeElement?.closest("#quota-rows li");
    const focused = focus && {
      name: focus.dataset.row,
      href: document.activeElement.getAttribute("href"),
      summary: document.activeElement.tagName === "SUMMARY",
    };
    const src = q.source;
    quotaSource = src;
    quotaReadings = q.rows.some((r) => r.at);
    readers();
    const rows = q.rows.map((r) => {
      const li = node("li", "quota-row");
      li.dataset.row = (r.unmapped ? "account " : "subscription ") + r.name;
      const head = node("div", "quota-head");
      head.append(node("strong", "", r.name));
      if (r.harness) head.append(" · " + r.harness);
      head.append(" · ", agentFold(r.agents, q.invalid));
      li.append(head);
      if (r.unmapped)
        li.append(
          node(
            "small",
            "",
            "This account is not in the subscription map of this server, so no agent is counted for it.",
          ),
        );
      if (r.reading === "none")
        li.append(node("div", "", "The service reports no reading."));
      else if (r.reading === "old" && src.status === "live")
        li.append(
          node(
            "div",
            "",
            "The reading of the service is too old to be current.",
          ),
        );
      for (const w of r.windows || []) li.append(windowRow(w, r));
      return li;
    });
    const unknown = node("li", "quota-row");
    unknown.dataset.row = "not known";
    const head = node("div", "quota-head");
    head.append(
      node("strong", "", "Subscription not known"),
      " · ",
      agentFold(q.unknown, q.invalid),
    );
    unknown.append(
      head,
      node(
        "div",
        "",
        "No quota can be shown for an agent whose subscription this server does not know.",
      ),
    );
    box.replaceChildren(...rows, unknown);
    for (const li of box.children) {
      const d = li.querySelector("details");
      if (d && open.has(li.dataset.row)) d.open = true;
      if (focused && focused.name === li.dataset.row) {
        const target = focused.summary
          ? li.querySelector("summary")
          : [...li.querySelectorAll("a")].find(
              (a) => a.getAttribute("href") === focused.href,
            );
        target?.focus({ preventScroll: true });
      }
    }
    const counted =
      q.rows.reduce((n, r) => n + r.agents.length, 0) + q.unknown.length;
    set(
      el("quota-sum"),
      q.invalid
        ? "No agent is counted by subscription while the census is not valid."
        : "The agents of all rows together are " +
            counted +
            ", of " +
            c.total +
            " agents online.",
    );
  }
  // Each step begins where the step below it would round up to 1000.
  const millions = (n) =>
    n >= 999.95e6
      ? (n / 1e9).toFixed(2) + " billion"
      : n >= 999500
        ? (n / 1e6).toFixed(1) + " million"
        : n >= 1e4
          ? Math.round(n / 1e3) + " thousand"
          : String(n);
  const utc = (at, options) =>
    new Date(at).toLocaleString("en-GB", { timeZone: "UTC", ...options });
  function tokens(t) {
    const src = t.source,
      live = src.status === "live";
    const total = el("token-total");
    if (t.total == null) {
      set(
        total,
        live && t.missing
          ? "Tokens: not known. The token service has no count for this UTC day yet."
          : sourceWords("Tokens", src),
      );
      set(el("token-period"), "");
      el("token-fidelity").replaceChildren();
    } else {
      total.replaceChildren(
        node("b", "", millions(t.total) + " tokens"),
        ", all harnesses that the token service of this host counts",
        ...(live
          ? [", counted ", dated(t.until), " ago"]
          : [
              ", last good reading " + clock(t.until),
              " · " + sourceState(src),
            ]),
      );
      const hm = { hour: "2-digit", minute: "2-digit" };
      set(
        el("token-period"),
        "Period: " +
          utc(t.from, { day: "numeric", month: "short" }) +
          ", " +
          utc(t.from, hm) +
          " to " +
          utc(t.until, hm) +
          " UTC. This is the count of one UTC day as the token service keeps it, not a rolling 24 hours.",
      );
      const how = el("token-fidelity");
      how.replaceChildren(
        "How exact, as the token service reports it: " +
          (t.fidelity?.length ? t.fidelity.join(", ") : "not stated") +
          "." +
          (t.coverage && t.coverage !== "live"
            ? " The service marks this day as " +
              t.coverage.replaceAll("_", " ") +
              "."
            : ""),
      );
    }
  }
  function pageLink(id, page) {
    const link = el(id);
    link.parentElement.hidden = !page;
    if (page && link.getAttribute("href") !== page) link.href = page;
  }
  // The time of a read comes with each tick, not with the snapshot.
  let quotaSource, quotaRead, quotaReadings;
  function readers(tick) {
    if (tick) quotaRead = tick.read;
    if (!quotaSource) return;
    set(
      el("quota-reader"),
      quotaSource.status === "live"
        ? quotaRead
          ? "Read " + clock(quotaRead) + "."
          : ""
        : sourceWords("Quota", quotaSource) +
            (quotaReadings
              ? ". Each row shows its last good reading with its age. No row is marked as low."
              : "."),
    );
  }
  function hostParts(c) {
    quotaMeasure(el("capacity-quota"), c.quota, true);
    quotaRows(c);
    tokens(c.tokens);
    pageLink("quota-page", c.quota.page);
    pageLink("token-page", c.tokens.page);
  }
  const plantQuota = (q) => quotaMeasure(el("plant-quota"), q, false);
  return {
    measure,
    preview,
    render,
    source,
    sourceState,
    plantQuota,
    readers,
  };
}
