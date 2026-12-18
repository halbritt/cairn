"use strict";
function renderFactoryLine(line, { el, node, set, age, actions }) {
  const section = el("line-screen");
  section.hidden = false;
  const empty = line.invalid && location.pathname === "/line/no-project";
  set(el("line-name"), empty ? "No project" : line.invalid || line.name);
  document.title = (line.invalid || line.name) + " · Line · Cairn";
  for (const child of section.children)
    if (!child.matches(".last-good")) child.hidden = Boolean(line.invalid);
  const notice = el("line-empty");
  notice.hidden = !empty;
  if (empty) {
    const back = node("a", null, "Back to Plant");
    back.href = "/";
    notice.replaceChildren(
      "Every online agent currently has a project or belongs to a campaign. ",
      back,
    );
  }
  if (line.invalid) return;

  const since = (stamp) => {
    const t = node("time", null, age(Date.parse(stamp)));
    t.dateTime = stamp;
    t.title = new Date(stamp).toLocaleString();
    return t;
  };
  const date = (stamp) =>
    new Date(stamp).toLocaleString([], {
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
  const link = (path, text) => {
    const a = node("a", null, text);
    a.href = path;
    return a;
  };
  const item = (parent, ...contents) => {
    const li = node("li");
    li.append(...contents);
    parent.append(li);
    return li;
  };
  const replace = (id) => {
    const n = el(id);
    n.replaceChildren();
    return n;
  };
  const open = new Set(
    [...section.querySelectorAll("details[open][data-fold]")].map(
      (n) => n.dataset.fold,
    ),
  );
  const active = section.contains(document.activeElement)
    ? document.activeElement.dataset.focus
    : null;
  const fold = (key, title) => {
    const d = node("details"),
      summary = node("summary", null, title);
    d.dataset.fold = key;
    d.open = open.has(key);
    summary.dataset.focus = key;
    d.append(summary);
    return d;
  };
  const header = replace("line-header"),
    campaign = line.kind === "campaign";
  const agents = line.agents || [],
    offline = line.offline || [];
  const meta = node("p", "line-meta");
  meta.append(
    (campaign
      ? "Campaign"
      : line.kind === "project"
        ? "Project, no campaign"
        : "No project") +
      " · " +
      (agents.length - (line.also?.length || 0)) +
      (line.also?.length ? " online here · " : " online · ") +
      offline.length +
      " offline",
  );
  if (line.root) meta.append(" · Root " + line.root);
  if (line.created) meta.append(" · ", since(line.created), " old");
  header.append(meta);
  if (line.purpose) {
    const d = fold("purpose", campaign && line.brief ? "Campaign charter" : line.purpose.split(/\r?\n/)[0]);
    d.className = "line-purpose";
    d.append(node("p", null, line.purpose));
    header.append(d);
  }
  if (line.also?.length) {
    const d = fold(
      "also",
      line.also.length + " also in this line, counted elsewhere",
    );
    for (const a of line.also)
      d.append(
        node(
          "p",
          null,
          a.label + " also in this line, counted in " + a.counted_in,
        ),
      );
    header.append(d);
  }
  if (campaign) {
    actions.write(header);
    const counts = Object.entries(line.assignments || {}).map(
      ([k, n]) => n + " " + k.replaceAll("_", " "),
    );
    const hasTickets = line.tickets?.length || line.ticket_history?.length;
    if (counts.length || !hasTickets)
      header.append(
        node(
          "p",
          "line-counts",
          counts.length ? "Assignments: " + counts.join(", ") : "No assignments",
        ),
      );
  } else
    header.append(
      node(
        "p",
        null,
        "Cairn has no campaign assignments, gates or roles for these agents.",
      ),
    );
  const brief = replace("line-brief");
  if (line.brief) {
    const b = line.brief;
    const attribution = node("p", "line-meta");
    attribution.append(
      b.author, " · revised ", since(b.as_of), " ago · version " + b.version,
    );
    const source = fold("brief-source", "Record reference");
    source.append(node("code", null, b.record_id + " · version " + b.version));
    brief.append(
      node("h3", null, "Campaign brief"),
      node("strong", null, b.headline),
      attribution,
      node("p", "brief-body", b.body),
      source,
    );
  }
  const gates = replace("line-gates"),
    all = line.gates || [];
  if (campaign) {
    const owners = all.filter((g) => g.owner),
      more = all.filter((g) => !g.owner);
    function gate(g) {
      const p = node("p", g.owner ? "owner-gate" : "");
      const text =
        (g.owner ? "Needs you · " : "") +
        g.kind +
        " · " +
        g.title +
        (g.assignee ? " · " + g.assignee : "") +
        (g.owner_decision ? " · waiting on decision from owner" : "");
      p.append(
        g.key ? link("/needs?row=" + encodeURIComponent(g.key), text) : text,
      );
      if (g.due) p.append(" · due " + date(g.due));
      else p.append(" · ", since(g.since));
      return p;
    }
    for (const g of owners) gates.append(gate(g));
    if (more.length) {
      const d = fold(
        "gates",
        more.length +
          " " +
          (owners.length ? "more " : "") +
          "gate" +
          (more.length === 1 ? "" : "s"),
      );
      d.className = "line-gate-list";
      if (!section.dataset.rendered && innerWidth > 650) d.open = true;
      for (const g of more) d.append(gate(g));
      gates.append(d);
    } else if (!all.length) gates.append(node("p", null, "No open gates"));
  }
  const tickets = replace("line-tickets");
  if (campaign) {
    tickets.append(node("h3", null, "Campaign tickets"));
    const activeTickets = line.tickets || [], closedTickets = line.ticket_history || [];
    if (activeTickets.length || closedTickets.length) {
      const board = node("div", "ticket-board");
      const cardFor = (t, closed) => {
        const card = fold("ticket/" + (t.fold_id || t.key), "");
        card.className = "line-ticket";
        const summary = card.firstElementChild;
        summary.append(node("span", "ticket-key", t.key),
          node("strong", "ticket-title", t.summary),
          node("span", "ticket-holder", (closed ? "Last owner · " : "Next · ") + t.owner));
        if (closed) summary.append(node("span", "ticket-disposition", t.disposition || t.status));
        const fields = node("dl");
        const field = (label, value, reference = false) => {
          const content = node("dd");
          content.append(value && reference ? node("code", null, value) : value || "Unavailable");
          fields.append(node("dt", null, label), content);
        };
        const record = (r) => (r ? r.record_id + " · version " + r.version : "");
        field("Acceptance", t.acceptance);
        if (t.resolution) field("Resolution", t.resolution);
        field("Source evidence", record(t.source), true);
        field("Result evidence", record(t.result), true);
        field("Event reference", t.event, true);
        field("Delivery reference", t.delivery, true);
        card.append(fields);
        return card;
      };
      for (const [status, title] of [["planned", "Planned"], ["dispatched", "Dispatched"],
        ["in_progress", "In progress"], ["review", "Review"], ["closed", "Closed"]]) {
        const closed = status === "closed";
        const entries = closed ? closedTickets : activeTickets.filter((t) => t.status === status);
        const lane = node("section", "ticket-lane");
        lane.dataset.stage = status;
        const heading = node("h4", null, title);
        heading.append(node("span", "ticket-count", String(entries.length)));
        lane.append(heading);
        if (entries.length) {
          const list = node("ul");
          lane.append(list);
          let destination = list;
          for (const [index, t] of entries.entries()) {
            if (closed && index === 3) {
              const history = fold("ticket-history", "Earlier closed (" + (entries.length - index) + ")");
              destination = node("ul");
              history.append(destination);
              lane.append(history);
            }
            item(destination, cardFor(t, closed));
          }
        }
        board.append(lane);
      }
      tickets.append(board);
    } else {
      tickets.append(node("p", "line-meta", "No campaign tickets yet."));
    }
  }
  const deliverables = replace("line-deliverables");
  if (campaign) {
    deliverables.append(node("h3", null, "Deliverables"));
    const entries = line.deliverables || [];
    if (entries.length) {
      const list = node("ul");
      for (const d of entries) {
        const card = fold("deliverable/" + (d.fold_id || d.key), "");
        const summary = card.firstElementChild;
        summary.append(node("span", "ticket-key", d.key),
          node("strong", "ticket-title", d.title));
        if (d.completed_at) summary.append(node("span", "ticket-holder", "Completed · " + date(d.completed_at)));
        const fields = node("dl");
        const field = (label, value, reference = false) => {
          const content = node("dd");
          content.append(value && reference ? node("code", null, value) : value || "Unavailable");
          fields.append(node("dt", null, label), content);
        };
        const record = (r) => (r ? r.record_id + " · version " + r.version : "");
        if (d.disposition) field("Disposition", d.disposition);
        if (d.resolution) field("Resolution", d.resolution);
        field("Source evidence", record(d.source), true);
        field("Result evidence", record(d.result), true);
        field("Event reference", d.event, true);
        field("Delivery reference", d.delivery, true);
        card.append(fields);
        const row = item(list, card);
        row.className = "line-ticket line-deliverable";
        const toolbar = node("div", "line-deliverable-actions");
        const holder = node("span", "ticket-holder", "Owner · ");
        holder.append(/^agent-\d+$/.test(d.owner || "") ? link("/agent/" + d.owner, d.owner) : d.owner || "Unknown agent");
        toolbar.append(holder);
        const focus = card.dataset.fold;
        if (d.source && d.result &&
            d.source.record_id === d.result.record_id && d.source.version === d.result.version) {
          actions.evidence(toolbar, d.source, "Read evidence", focus + "/source");
        } else {
          if (d.source) actions.evidence(toolbar, d.source, "Read source evidence", focus + "/source");
          if (d.result) actions.evidence(toolbar, d.result, "Read result evidence", focus + "/result");
        }
        row.append(toolbar);
      }
      deliverables.append(list);
    } else {
      deliverables.append(node("p", "line-meta", "No deliverables marked yet."));
    }
  }
  const assignments = replace("line-assignments");
  if (line.work?.length) {
    const rows = fold("work", "Assignments (" + line.work.length + ")");
    const list = node("ul");
    for (const w of line.work) {
      const entry = item(list, w.summary, " · ", w.status.replaceAll("_", " "), " · ", w.assignee);
      for (const issue of w.issues || [])
        entry.append(" · ", issue.url ? link(issue.url, issue.name) : issue.name);
    }
    rows.append(list);
    assignments.append(rows);
  }
  const landings = replace("line-landings");
  if (line.landings?.length) {
    landings.append(node("h3", null, "Recent campaign landings"));
    const list = node("ul");
    for (const l of line.landings) {
      const sha = node("code", null, l.commit.slice(0, 12));
      sha.title = l.commit;
      item(list, l.project, " ", sha, " · ", l.subject, " · ", since(l.at), " ago");
    }
    landings.append(list);
  }
  const working = agents.find(
      (a) => a.state === "working" || a.state === "busy",
    ),
    workingLine = replace("line-working");
  if (working && agents[0] !== working)
    workingLine.append(
      node("b", null, "Working · " + working.label),
      " · ",
      working.task,
    );
  const list = replace("line-agents"),
    requests = line.requests || [];
  // CAIRN-866: members online whose context room cannot be judged, apart
  // from the 90% rule: no fill known, or a token count with no window size.
  // Offline and stopped members are not in this list.
  const unjudged = agents.filter((a) => a.context.used == null);
  const judged = el("line-unjudged");
  judged.hidden = !unjudged.length;
  judged.replaceChildren();
  if (unjudged.length) {
    judged.append(
      unjudged.length +
        (unjudged.length === 1
          ? " agent's context room cannot be judged: "
          : " agents' context room cannot be judged: "),
    );
    unjudged.forEach((a, i) => {
      if (i) judged.append(", ");
      judged.append(link("/agent/" + a.label, a.label), " (" + a.context.reason.toLowerCase() + ")");
    });
  }
  const tokenCount = (n) =>
    n >= 1e6
      ? (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + "M"
      : n >= 1e3
        ? Math.round(n / 1e3) + "k"
        : String(n);
  // "N% · X of Y tokens", from the measured count and window size.
  const measure = (c) =>
    (c.used > 100 ? "over 100% used" : c.used + "%") +
    (c.tokens != null && c.window != null
      ? " · " + tokenCount(c.tokens) + " of " + tokenCount(c.window) + " tokens"
      : " used");
  for (const a of agents) {
    const identity = node("div"),
      station = link("/agent/" + a.label, a.label);
    station.dataset.focus = a.label;
    identity.append(station, " ", node("small", null, a.role || ""));
    if (a.context.used == null)
      identity.append(node("span", "line-unjudged-mark", "Context room cannot be judged"));
    const state = node("span", "line-state", a.state);
    state.dataset.state = a.state;
    identity.prepend(state, " ");
    const task = node("div", "line-task");
    task.append(node("span", null, a.task), node("small", null, a.source));
    if (a.reported_task)
      task.append(node("div", null, a.reported_task), node("small", null, "Reported task"));
    if (a.no_task_reported && a.task !== "No task reported")
      task.append(node("small", null, "No task reported"));
    if (a.ledger_counts)
      task.append(node("small", null, "Campaign ledger · " + a.ledger_counts));
    const flow = node("div", "line-flow");
    if (a.held) {
      const noun = a.held_kind || "delivery";
      const plural = noun === "delivery" ? "deliveries" : noun + "s";
      const p = node(
        "div",
        null,
        "Holds " + a.held + " " + (a.held === 1 ? noun : plural),
      );
      if (a.held_since) p.append(" for ", since(a.held_since));
      flow.append(p);
    }
    if (a.queue) {
      const p = node("div", null, a.queue + " queued · oldest ");
      p.append(since(a.oldest));
      flow.append(p);
    }
    const outgoing = requests.filter(
      (r) => r.sender === a.label && (!r.group || r.group === "open"),
    );
    if (outgoing.length) {
      const p = node("div", null, factoryRequestText(outgoing[0]) + " · ");
      p.append(since(outgoing[0].since));
      flow.append(p);
      if (outgoing.length > 1)
        flow.append(
          link("#line-requests", outgoing.length - 1 + " more requests"),
        );
    }
    for (const w of a.waits || [])
      flow.append(
        node(
          "div",
          null,
          "Registered wait on " + w.on + ", until " + date(w.until),
        ),
      );
    const c = a.context,
      room = node("div", "line-context");
    if (c.measured_from) room.title = "Measured from the " + c.measured_from;
    if (c.used == null && c.tokens != null) {
      room.append(
        tokenCount(c.tokens) + " tokens used, measured ",
        since(c.at),
        " ago",
        node("small", null, c.reason.replace(/^Window size/, "window size")),
      );
      // CAIRN-884: why no size is known, in the reader's words.
      if (c.window_rule) room.lastChild.title = c.window_rule;
    } else if (c.used == null) {
      room.append("Context not known", node("small", null, c.reason));
    } else {
      room.append(
        (c.reason ? c.reason + " · " : "") + measure(c) + ", measured ",
        since(c.at),
        " ago",
      );
      // CAIRN-884: a size that a stated rule gives is marked, with the rule.
      if (c.window_source === "assumed") {
        const assumed = node("small", "line-assumed", "window size assumed");
        assumed.title = c.window_rule || "";
        room.append(assumed);
      }
      if (!c.reason) {
        const bar = node("meter");
        bar.min = 0;
        bar.max = 100;
        bar.value = c.used;
        bar.setAttribute("aria-label", "Context used, limit 90% used");
        bar.title = "Limit: 90% used";
        const track = node("div", "line-meter");
        track.append(bar);
        room.append(track);
      }
    }
    if (c.compactions_unknown) room.append(node("small", null, "Compactions unknown"));
    else if (c.compactions != null) {
      room.append(
        node(
          "small",
          null,
          (c.partial ? "At least " : "") +
            c.compactions +
            " compaction" +
            (c.compactions === 1 ? "" : "s"),
        ),
      );
    }
    item(list, identity, task, flow, room);
  }
  if (!agents.length) item(list, "No agent online");
  // CAIRN-893: an offline member with something open (a hold, a pending
  // queue or a wait on it) stays outside the fold. The fold keeps its own
  // element, so it stays as the owner left it while the page updates.
  const hasWork = (a) => a.held || a.queue || a.waited_by?.length;
  // The last figure that the window observation still holds for a stopped
  // member, plain: no meter and no mark.
  const lastKnown = (a) => {
    const c = a.context;
    if (!c) return null;
    const p = node(
      "small",
      "line-last-known",
      "Last known context: " +
        (c.used == null ? tokenCount(c.tokens) + " tokens, window size not known" : measure(c)) +
        ", measured ",
    );
    p.append(since(c.at), " ago");
    return p;
  };
  const openOffline = offline.filter(hasWork),
    folded = offline.filter((a) => !hasWork(a));
  const openList = replace("line-offline-open");
  openList.hidden = !openOffline.length;
  for (const a of openOffline) {
    const li = item(
      openList,
      node("span", "line-state", "offline"),
      " ",
      link("/agent/" + a.label, a.label),
      " · " +
        a.role +
        " · " +
        (a.seen ? "last seen " + date(a.seen) : "last seen unknown"),
    );
    const work = node("div", "line-flow");
    if (a.held)
      work.append(
        node("div", null, "Holds " + a.held + (a.held === 1 ? " delivery" : " deliveries")),
      );
    if (a.queue) {
      const p = node("div", null, a.queue + " queued · oldest ");
      p.append(since(a.oldest));
      work.append(p);
    }
    if (a.waited_by?.length)
      work.append(
        node("div", null, a.waited_by.join(", ") + (a.waited_by.length === 1 ? " waits" : " wait") + " on it"),
      );
    const last = lastKnown(a);
    if (last) work.append(last);
    work.append(node("small", null, "Actions not available: the agent is offline."));
    li.append(work);
  }
  const off = el("line-offline");
  off.hidden = !folded.length;
  set(off.querySelector("summary"), "+" + folded.length + " offline");
  const offList = off.querySelector("ul");
  offList.replaceChildren();
  for (const a of folded) {
    const li = item(
      offList,
      a.label +
        " · " +
        a.role +
        " · " +
        (a.seen ? "last seen " + date(a.seen) : "last seen unknown") +
        " · Actions not available: the agent is offline.",
    );
    const last = lastKnown(a);
    if (last) li.append(" ", last);
  }
  const messages = el("line-messages"),
    scroll = messages.scrollTop;
  messages.replaceChildren();
  for (const m of line.messages || []) {
    const row = item(
      messages,
      m.sender +
        " → " +
        m.to +
        " · " +
        m.kind +
        (m.summary ? " · " + m.summary : "") +
        " · ",
      since(m.at),
    );
    actions.read(row, m);
  }
  if (!messages.children.length) item(messages, "No recent messages");
  messages.scrollTop = scroll;
  const pairs = replace("line-requests");
  for (const r of requests)
    item(
      pairs,
      r.sender +
        " · " +
        factoryRequestText(r) +
        (r.summary ? " · " + r.summary : "") +
        " · ",
      since(r.since),
    );
  if (!requests.length) item(pairs, "No open requests");
  if (active)
    section
      .querySelector('[data-focus="' + CSS.escape(active) + '"]')
      ?.focus({ preventScroll: true });
  section.dataset.rendered = "true";
}

function factoryRequestText(r) {
  if (!r.group) return "no reply yet from " + (r.missing || []).join(", ");
  let text =
    (r.incomplete ? "at least " : "") +
    (r.counted || 0) +
    " of " +
    r.total +
    " replied";
  if (r.missing?.length)
    text += " · no reply from " + (r.missing || []).join(", ");
  if (r.cancelled) text += ", " + r.cancelled + " cancelled";
  if (r.group === "collected") text += " · closed: all " + r.total + " replied";
  if (r.group === "partial")
    text += " · closed with " + (r.counted || 0) + " of " + r.total;
  if (r.group === "incomplete") text += " · closed, not complete";
  for (const [k, n] of Object.entries(r.other || {})) {
    text +=
      " · " +
      n +
      " " +
      (k === "unmatched"
        ? n === 1
          ? "reply that matches no member"
          : "replies that match no member"
        : k + (n === 1 ? " reply" : " replies"));
  }
  return text;
}
