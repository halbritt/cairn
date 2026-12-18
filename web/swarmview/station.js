"use strict";
function factoryDetailPage(scope, label, { el, node, set, age, state }) {
  const line = scope === "line";
  const screen = el(scope + "-screen"),
    form = el(scope + "-form"),
    reader = el("station-reader"),
    result = el(scope + "-result");
  if (!line) {
    document.body.classList.add("station-page");
    document.querySelector("h1").id = "station-name";
    set(el("station-name"), label);
    document.title = label + " · Station · Cairn";
    document.querySelector("header nav a").removeAttribute("aria-current");
  }
  const waiting =
    "Waiting for a fresh " + (line ? "Line" : "Station") + " snapshot.";
  let current,
    readController,
    readTarget,
    operation,
    version = 0;
  const rows = (v) => v || [];
  const evidenceTarget = (ref) => ref && ref.record_id + "@" + ref.version;
  const paragraph = (text) => node("p", "", text);
  const heading = (text) => node("h2", "", text);
  const link = (l) => {
    if (!l.url) return node("span", "", l.name);
    const a = node("a", "", l.name);
    a.href = l.url;
    return a;
  };
  const button = (text, fn, reason) => {
    const b = node("button", "", text);
    b.type = "button";
    b.disabled = !!reason;
    b.onclick = fn;
    if (!reason) b.dataset.stationLive = "";
    return b;
  };
  const control = (parent, text, fn, reason) => {
    const b = button(text, fn, reason);
    if (parent.id === "station-buttons") b.dataset.row = text;
    const wrap = node("div", "station-control");
    wrap.append(b);
    if (reason) wrap.append(node("small", "", reason));
    parent.append(wrap);
    return b;
  };
  const when = (stamp) =>
    stamp ? new Date(stamp).toLocaleString() : "not known";
  const duration = (stamp) => {
    if (!stamp) return "age not known";
    const n = node("time", "", age(Date.parse(stamp)));
    n.dateTime = stamp;
    return n;
  };
  // The identity of the session as its sources reported it. A value that no
  // source reported is named as missing, never left out.
  function identityRows(a, live) {
    // On a live Station the line below these names the pane or says why
    // none is known, so the address appears only when there is one.
    return [
      "Project: " + (a.project || "not reported"),
      "Model: " + (a.model || "not reported"),
      "Harness: " + (a.harness || "not reported"),
      "Host: " + (a.host || "not known"),
      a.pane
        ? "Herdr pane: " + a.pane
        : live
          ? ""
          : "Herdr pane: none, the session is not online",
    ]
      .filter(Boolean)
      .map(paragraph);
  }
  function entryLinks(write) {
    const target = el("station-links");
    target.append(
      link({ url: "/agents", name: "Agent directory" }),
      " · ",
      link({ url: "#station-inbox", name: "Inspect inbox" }),
    );
    if (!write) return;
    const message = link({ url: "#station-controls", name: "Message" });
    message.setAttribute("aria-label", "Message " + label + " through Cairn");
    target.append(" · ", message);
  }
  // A link that names a part of this screen moves focus there once, also
  // when the part is drawn after the page opened.
  let focusedPart = "";
  function focusPart() {
    const id = location.hash.slice(1);
    if (
      !["station-inbox", "station-controls"].includes(id) ||
      focusedPart === id
    )
      return;
    focusedPart = id;
    el(id).focus({ preventScroll: true });
    el(id).scrollIntoView({ block: "start" });
  }
  addEventListener("hashchange", () => {
    focusedPart = "";
    focusPart();
  });
  function section(parent, title, items, empty, draw, description) {
    const h = heading(title);
    if (title === "Recently ended" || title === "Messages")
      h.className = "station-history";
    parent.append(h);
    if (description) parent.append(description);
    if (!items.length) {
      parent.append(paragraph(empty));
      return;
    }
    const list = node("ul");
    for (const x of items) {
      const li = node("li");
      draw(li, x);
      list.append(li);
    }
    parent.append(list);
  }
  function clearBody() {
    readController?.abort();
    readController = null;
    readTarget = "";
    reader.querySelector("pre").textContent = "";
    el("message-recipients").replaceChildren();
    if (reader.open) reader.close();
  }
  reader.querySelector("button").onclick = clearBody;
  reader.addEventListener("close", () => {
    if (!reader.open) clearBody();
  });
  function clear() {
    version++;
    clearBody();
    operation = null;
    form.replaceChildren();
    set(result, "");
  }
  window.addEventListener("pagehide", clear);
  function ready() {
    // A fresh record enables reading a visible message or cancelling a pending request.
    const live = Boolean(
      (line
        ? current && !current.invalid
        : current?.label === label || (current?.invalid && current?.identity)) &&
        state().ready,
    );
    set(
      el(scope + "-availability"),
      current?.census_invalid
        ? "Census not valid. Actions unavailable."
        : live || (line && current?.kind !== "campaign")
          ? ""
          : waiting,
    );
    for (const b of screen.querySelectorAll("[data-station-live]"))
      b.disabled =
        !live ||
        !!operation?.busy ||
        (current?.census_invalid && !b.dataset.row?.startsWith("message/"));
    if (!live && readTarget) clearBody();
  }
  async function api(path, target, payload, signal) {
    const g = state();
    if (!g.ready || (path !== "message" && current?.census_invalid))
      throw Error(waiting);
    const prefix = line ? "X-Line-" : "X-Station-";
    const headers = {
      [prefix + "Stream"]: g.stream,
      [prefix + "Cursor"]: g.cursor,
    };
    if (payload) {
      const r = await fetch("/api/auth/session", { signal });
      const auth = await r.json();
      if (!auth.authenticated) {
        clear();
        location.reload();
        throw Error("Session ended.");
      }
      headers["X-CSRF-Token"] = auth.csrf_token;
      headers["Content-Type"] = "application/json";
    }
    const q = new URLSearchParams({ id: label });
    if (target) q.set("target", target);
    const r = await fetch("/api/swarm/" + scope + "/" + path + "?" + q, {
      method: payload ? "POST" : "GET",
      headers,
      body: payload && JSON.stringify(payload),
      signal,
    });
    if (r.status === 401) {
      clear();
      location.reload();
      throw Error("Session ended.");
    }
    const d = await r.json().catch(() => ({}));
    if (!r.ok && !d.preview)
      throw Error(d.error || "This target is unavailable.");
    return d;
  }
  async function read(id, evidence = false) {
    clearBody();
    const ctl = new AbortController();
    readController = ctl;
    readTarget = id;
    el("message-reading-title").textContent = evidence ? "Deliverable evidence" : "Message detail";
    reader.querySelector("pre").textContent = evidence ? "Reading evidence…" : "Reading message…";
    reader.showModal();
    try {
      const d = await api("message", id, null, ctl.signal);
      if (readController === ctl && state().ready) {
        reader.querySelector("pre").textContent = d.withheld
          ? "Text withheld"
          : d.body + (d.truncated ? "\n[Text truncated]" : "");
        if (line && !evidence) {
          section(
            el("message-recipients"),
            "Recipients",
            rows(d.recipients),
            "No recorded delivery.",
            (li, r) =>
              li.append(
                r.name + " · " + (r.state === "settled" ? "handled" : r.state),
              ),
          );
        }
      }
    } catch (e) {
      if (readController === ctl)
        reader.querySelector("pre").textContent = e.message;
    }
  }
  function closeForm() {
    operation = null;
    form.replaceChildren();
    ready();
  }
  function begin(op, target) {
    if (operation?.busy) return;
    operation = { op, target, request_id: crypto.randomUUID() };
    set(result, "");
    form.replaceChildren();
    return operation;
  }
  function field(title, tag, options) {
    const l = node("label");
    const caption = node("span", "", title);
    caption.id = "station-field-" + title.toLowerCase().replaceAll(" ", "-");
    const n = node(tag);
    n.setAttribute("aria-labelledby", caption.id);
    l.append(caption);
    if (options)
      for (const [value, name] of options) {
        const o = node("option", "", name);
        o.value = value;
        n.append(o);
      }
    l.append(n);
    form.append(l);
    return n;
  }
  function submitControl(title, prepare) {
    const own = operation;
    control(form, title, async () => {
      if (operation !== own || own.busy) return;
      const input = prepare();
      if (!input) return;
      const signature = JSON.stringify(input);
      if (own.signature && own.signature !== signature)
        own.request_id = crypto.randomUUID();
      own.signature = signature;
      own.busy = true;
      ready();
      const turn = version;
      try {
        const d = await api("action/" + own.op, null, {
          ...input,
          request_id: own.request_id,
        });
        if (version !== turn || own !== operation) return;
        if (d.preview) {
          own.request_id = crypto.randomUUID();
          showPreview(own, d.preview);
          set(result, d.error);
          return;
        }
        closeForm();
        set(
          result,
          {
            sent: "Sent. Check the message envelope for receipt.",
            cancelled: "Cancelled.",
            already_terminal: "This delivery already ended.",
            cancel_pending: "Cancel pending.",
            replied:
              "Replied. The delivery stays in your inbox until you acknowledge it.",
          }[d.outcome] || d.outcome,
        );
        // The form is gone; the outcome takes the focus.
        result.tabIndex = -1;
        result.focus({ preventScroll: false });
      } catch (e) {
        if (version === turn && operation === own) set(result, e.message);
      } finally {
        own.busy = false;
        ready();
      }
    });
    control(form, "Close", () => {
      if (!own.busy) closeForm();
    });
    ready();
  }
  function compose(replace) {
    const op = begin(replace ? "replace" : "send");
    if (!op) return;
    form.append(
      heading(
        replace
          ? "Replace my earlier notice"
          : line
            ? "Write to the lead"
            : "Write to " + label,
      ),
    );
    const notice = replace
      ? field(
          "Earlier notice",
          "select",
          rows(current.replacements).map((x) => [x.id, x.text || "Notice"]),
        )
      : null;
    const kind = replace
      ? null
      : field("Kind", "select", [
          ["request", "Request"],
          ["notice", "Notice"],
        ]);
    const action = field("Action requested", "select", [
      ["none", "None"],
      ["review", "Review"],
      ["decide", "Decide"],
    ]);
    const update = () => {
      action.parentElement.hidden = kind?.value === "request";
    };
    if (kind) kind.onchange = update;
    update();
    const summary = field("Summary", "input");
    summary.maxLength = 280;
    const body = field("Message", "textarea");
    submitControl(replace ? "Replace notice" : "Send", () => {
      if (!summary.value.trim() || !body.value.trim()) {
        set(result, "Enter a summary and a message.");
        return;
      }
      if (new TextEncoder().encode(summary.value).length > 280) {
        set(result, "Shorten the summary to 280 UTF-8 bytes.");
        return;
      }
      return {
        target: notice?.value,
        kind: kind?.value || "notice",
        action: kind?.value === "request" ? "" : action.value,
        summary: summary.value,
        body: body.value,
      };
    });
    if (!line && !replace)
      control(
        form,
        "Replace my earlier notice",
        () => compose(true),
        rows(current.replacements).length
          ? ""
          : "No pending notice of yours can be replaced.",
      );
    summary.focus();
  }
  function showPreview(own, p) {
    form.replaceChildren();
    form.append(
      heading(own.op === "cancel-request" ? "Cancel this request" : "Cancel one delivery"),
      paragraph("Recipient: " + p.recipient + " · " + p.state),
      paragraph("Delivery " + p.target),
      paragraph("Other deliveries: " + (rows(p.siblings).join(", ") || "none")),
      paragraph("Direct reply waits that keep waiting: " + p.direct_waits),
    );
    if (p.group)
      form.append(
        paragraph(
          "Group " +
            p.group +
            " · " +
            p.responded +
            " of " +
            p.expected +
            " replied · " +
            (p.counted
              ? "this reply counts"
              : "no counted reply from this recipient") +
            " · group closure waits: " +
            p.closure_waits,
        ),
      );
    if (!p.available) {
      form.append(paragraph("Unavailable: " + (p.refusal || p.state)));
      control(form, "Close", closeForm).focus();
      return;
    }
    const reason = field("Reason", "input");
    reason.focus();
    submitControl("Confirm cancellation", () => {
      const length = Array.from(reason.value.trim()).length;
      if (length < 8 || length > 4000) {
        set(result, "Enter a cancellation reason of 8 to 4,000 characters.");
        return;
      }
      return {
        target: own.target,
        preview_token: p.preview_token,
        reason: reason.value,
      };
    });
  }
  async function preview(id) {
    const own = begin("cancel-delivery", id);
    if (!own) return;
    try {
      const d = await api("action/cancel-preview", id);
      if (operation === own) showPreview(own, d);
    } catch (e) {
      if (operation === own) {
        closeForm();
        set(result, e.message);
      }
    }
  }
  async function previewRequest(id) {
    const own = begin("cancel-request", id);
    if (!own) return;
    try {
      const d = await api("action/cancel-request-preview", id);
      if (operation === own) showPreview(own, d);
    } catch (e) {
      if (operation === own) {
        closeForm();
        set(result, e.message);
      }
    }
  }
  function cancelWait(w) {
    if (!begin("cancel-wait", w.id)) return;
    form.append(
      heading("Cancel this wait"),
      paragraph(
        w.owner + " waits on " + w.on.join(", ") + " until " + when(w.until),
      ),
    );
    submitControl("Confirm cancellation", () => ({
      target: w.id,
      owner: w.owner,
      guard: w.guard,
    }));
    form.querySelector("button")?.focus();
  }
  // Reply (owner decision 3): one response that names the request as its
  // cause. The owner's delivery stays in the inbox until it is acknowledged.
  function reply(r) {
    if (!begin("reply", r.id)) return;
    form.append(
      heading("Reply to " + label),
      paragraph("Request: " + (r.text || "No summary")),
      paragraph(
        "The reply names this request as its cause. The delivery stays in your inbox until you acknowledge it.",
      ),
    );
    const summary = field("Summary", "input");
    summary.maxLength = 280;
    const body = field("Message", "textarea");
    submitControl("Send reply", () => {
      if (!summary.value.trim() || !body.value.trim()) {
        set(result, "Enter a summary and a message.");
        return;
      }
      if (new TextEncoder().encode(summary.value).length > 280) {
        set(result, "Shorten the summary to 280 UTF-8 bytes.");
        return;
      }
      return { target: r.id, summary: summary.value, body: body.value };
    });
    summary.focus();
  }
  function render(d) {
    if (line) {
      if (
        readTarget &&
        !rows(d.messages).some((m) => m.id === readTarget && m.readable) &&
        !rows(d.deliverables).some((item) => [item.source, item.result].some((ref) => evidenceTarget(ref) === readTarget))
      )
        clearBody();
      if (
        current &&
        (d.invalid ||
          current.root !== d.root ||
          d.lead_unavailable !== current.lead_unavailable)
      )
        clear();
      current = d;
      renderFactoryLine(d, {
        el,
        node,
        set,
        age,
        actions: {
          read(parent, message) {
            const b = control(
              parent,
              "Read this message",
              () => read(message.id),
              message.readable ? "" : "Read this question on the board.",
            );
            if (message.readable) b.dataset.focus = "message/" + message.id;
          },
          evidence(parent, item, label, focus) {
            const target = evidenceTarget(item);
            const b = control(parent, label, () => read(target, true), "");
            b.dataset.focus = focus;
          },
          write(parent) {
            const b = control(
              parent,
              "Write to the lead",
              () => compose(false),
              d.lead_unavailable,
            );
            b.dataset.focus = "write-lead";
          },
        },
      });
      ready();
      return;
    }
    const focus = screen.contains(document.activeElement)
      ? document.activeElement.dataset.row
      : null;
    const previous = current;
    current = d;
    screen.hidden = false;
    for (const id of [
      "station-line",
      "station-links",
      "station-work",
      "station-buttons",
      "station-inbox",
      "station-agent",
    ])
      el(id).replaceChildren();
    if (d.invalid || d.label !== label) {
      // A record drawn again keeps an open cancellation and its outcome.
      if (!(d.identity && previous?.invalid && previous?.identity)) clear();
      el("station-line").append(
        d.invalid || "Station unavailable.",
        " ",
        link({ url: "/", name: "Back to Plant" }),
      );
      if (d.last_seen) {
        const seen = duration(d.last_seen);
        seen.title = when(d.last_seen);
        el("station-line").append(" · Last seen ", seen, " ago");
      }
      if (d.needs_key)
        el("station-line").append(
          " · ",
          link({
            url: "/needs?row=" + encodeURIComponent(d.needs_key),
            name: "Its row in Needs you",
          }),
        );
      if (d.identity) {
        entryLinks(false);
        const agent = el("station-agent");
        agent.append(heading("Agent"), ...identityRows(d.identity, false));
        const inbox = el("station-inbox");
        inbox.append(
          heading("Inbox"),
          paragraph(
            "This session is offline. You can read a message or cancel a pending request.",
          ),
        );
        const entry = (li, x) => {
          li.append(
            x.kind + " from " + x.from + " · " + (x.final || x.state) + " · ",
            duration(x.at),
            paragraph(x.text || "No summary"),
          );
          if (x.message)
            control(li, "Read this message", () => read(x.message)).dataset.row = "message/" + x.message;
          if (x.id)
            control(
              li,
              "Cancel this request",
              () => previewRequest(x.id),
              x.state === "pending"
                ? ""
                : "Held by " + label + (x.at ? " since " + when(x.at) : ""),
            ).dataset.row = "delivery/" + x.id;
          const waiters = rows(x.waiting);
          if (!waiters.length) return;
          li.className = "station-waited";
          li.append(
            paragraph(
              waiters.join(", ") +
                (waiters.length === 1 ? " waits" : " wait") +
                " on this " +
                x.kind +
                ". It keeps this inbox in the current list of Needs you.",
            ),
          );
        };
        const open = [...rows(d.held), ...rows(d.queue)];
        if (readTarget && ![...open, ...rows(d.ended)].some((x) => x.message === readTarget)) clearBody();
        const waited = open.filter((x) => rows(x.waiting).length).length;
        inbox.append(
          paragraph(
            !open.length
              ? "No delivery is open here, so this inbox has no row in Needs you."
              : waited
                ? "An online agent waits on " +
                  waited +
                  " of the " +
                  (open.length + (d.remaining || 0)) +
                  " open deliveries, marked below. The row stays in the current list of Needs you while that agent waits and moves to Standing rows when it no longer does."
                : "No online agent waits on a delivery here, so the row of this inbox is in Standing rows of Needs you.",
          ),
        );
        if (open.length)
          inbox.append(
            paragraph(
              "A delivery leaves this list when the session returns and takes it, when you cancel a request here, or when it is ended another way outside this page. The recovery for stopped inboxes ends every open delivery of the session together, not one of them (docs/event-recovery.md).",
            ),
          );
        section(inbox, "Holds", rows(d.held), "Nothing held.", entry);
        section(inbox, "Queue", rows(d.queue), "Queue empty.", entry);
        if (d.remaining) inbox.append(paragraph(d.remaining + " more queued"));
        const ended = rows(d.ended);
        section(
          inbox,
          "Recently ended",
          ended,
          "No delivery has ended.",
          entry,
          d.ended_total > ended.length
            ? paragraph(
                "The newest " + ended.length + " of " + d.ended_total + ".",
              )
            : null,
        );
        focusPart();
      } else
        el("station-links").append(
          link({ url: "/agents", name: "Agent directory" }),
        );
      // A record drawn again keeps the focus on the same control.
      if (focus)
        Array.from(screen.querySelectorAll("[data-row]"))
          .find((b) => b.dataset.row === focus)
          ?.focus({ preventScroll: true });
      ready();
      return;
    }
    if (
      readTarget &&
      !rows(d.messages).some((m) => m.id === readTarget && m.readable)
    )
      clearBody();
    const back = el("station-line");
    back.append(
      link({ url: d.line.url, name: "Back to " + d.line.name }),
      " · " + d.state,
    );
    for (const l of rows(d.also)) back.append(" · Also in ", link(l));
    entryLinks(true);
    const work = el("station-work");
    work.append(
      heading("Works on"),
      node("strong", "", d.task),
      paragraph(d.source),
    );
    if (d.reported_task)
      work.append(node("strong", "", d.reported_task), paragraph("Reported task"));
    if (d.no_task_reported && d.task !== "No task reported")
      work.append(paragraph("No task reported"));
    if (d.ledger_counts)
      work.append(paragraph("Campaign ledger · " + d.ledger_counts));
    for (const t of rows(d.tracker)) work.append(link(t), " ");
    for (const x of rows(d.decisions)) {
      const p = paragraph("waiting on decision from owner · ");
      p.append(link(x));
      work.append(p);
    }
    const buttons = el("station-buttons");
    buttons.append(heading("Actions"));
    control(buttons, "Write to " + label, () => compose(false), "");
    control(
      buttons,
      "Replace my earlier notice",
      () => compose(true),
      rows(d.replacements).length
        ? ""
        : "No pending notice of yours can be replaced.",
    );
    section(
      buttons,
      "Requests to you",
      rows(d.to_you),
      "No open request from " + label + " is in your inbox.",
      (li, r) => {
        li.append(
          (r.text || "No summary") +
            " · " +
            (r.replied
              ? "replied " + when(r.replied) + ", not yet acknowledged"
              : r.closed
                ? "closed"
                : "waits for your reply") +
            " · ",
          duration(r.at),
        );
        control(
          li,
          "Reply",
          () => reply(r),
          r.replied
            ? "Already replied"
            : r.closed
              ? "Already ended: the request has closed"
              : "",
        ).dataset.row = "reply/" + r.id;
      },
    );
    if (d.to_you_more)
      buttons.append(
        paragraph(d.to_you_more + " more in your inbox; answer them from Needs you."),
      );
    const inbox = el("station-inbox");
    const delivery = (li, x) => {
      li.append(
        x.kind + " from " + x.from + " · " + x.state + " · ",
        duration(x.at),
        paragraph(x.text || "No summary"),
      );
      const b = control(
        li,
        x.kind === "request" ? "Cancel this request" : "Cancel this delivery",
        () => preview(x.id),
        x.state === "pending"
            ? ""
            : x.state === "ended"
              ? "Already ended · " + x.final
              : "Held by " +
                label +
                (x.at ? " since " + when(x.at) : " · start time not known"),
      );
      b.dataset.row = "delivery/" + x.id;
    };
    section(
      inbox,
      "Holds",
      [...rows(d.held), ...rows(d.ledger)],
      "Nothing held.",
      (li, item) => {
        if (item.id) {
          delivery(li, item);
          return;
        }
        li.append(
          "Ledger " + item.kind + " " + item.key + " · " + item.status,
          paragraph(item.summary),
        );
        if (item.due) li.append("Due " + when(item.due) + " ");
        for (const issue of rows(item.tracker)) li.append(link(issue), " ");
      },
    );
    const queueSummary = d.eligible
      ? paragraph(d.eligible + " eligible · oldest ")
      : null;
    if (queueSummary) queueSummary.append(duration(d.oldest));
    section(
      inbox,
      "Queue",
      rows(d.queue),
      "Queue empty.",
      delivery,
      queueSummary,
    );
    if (d.remaining) inbox.append(paragraph(d.remaining + " more queued"));
    if (rows(d.ended).length)
      section(inbox, "Recently ended", d.ended, "", delivery);
    const requests = (li, r) => {
      li.append(
        (r.summary || "Request") +
          " · from " +
          r.sender +
          " · " +
          factoryRequestText(r) +
          " · ",
        duration(r.since),
      );
    };
    section(
      inbox,
      "Open deliveries from this agent",
      rows(d.sent_deliveries),
      "None.",
      (li, delivery) => {
        li.append(
          delivery.kind + " to " + delivery.to + " · " + delivery.state + " · ",
          duration(delivery.at),
          paragraph(delivery.summary || "No summary"),
        );
      },
    );
    section(
      inbox,
      "Requests sent without a reply",
      rows(d.outgoing),
      "None.",
      requests,
    );
    section(
      inbox,
      "Requests still to answer",
      rows(d.incoming),
      "None.",
      requests,
    );
    section(
      inbox,
      "Registered waits",
      rows(d.waits),
      "No registered waits.",
      (li, w) => {
        li.append(
          w.state !== "waiting"
            ? w.owner + " · " + w.state
            : w.owner +
                " waits on " +
                w.on.join(", ") +
                " until " +
                when(w.until) +
                " ",
        );
        control(
          li,
          "Cancel this wait",
          () => cancelWait(w),
          w.state !== "waiting"
            ? "Already ended · " + w.state
            : !w.own
              ? "This wait belongs to " + w.owner + "."
              : "",
        ).dataset.row = "wait/" + w.id;
      },
    );
    section(
      inbox,
      "Messages",
      rows(d.messages),
      "No recent messages.",
      (li, m) => {
        li.append(
          m.kind + " · " + m.sender + " → " + m.to + " · ",
          duration(m.at),
          paragraph(
            (m.summary || "No summary") +
              (m.unseen ? " · sent, not yet seen" : ""),
          ),
        );
        control(
          li,
          "Read this message",
          () => read(m.id),
          m.readable ? "" : "Message body withheld.",
        ).dataset.row = "message/" + m.id;
      },
    );
    const agent = el("station-agent"),
      c = d.context;
    agent.append(heading("Context room"));
    if (c.used == null) {
      if (c.tokens != null) {
        // CAIRN-866: a count with no window size has no percentage.
        const measured = paragraph(
          c.tokens + " tokens used · " + c.reason.toLowerCase() + " · measured ",
        );
        const at = duration(c.at);
        at.title = when(c.at);
        measured.append(at, " ago" + (c.measured_from ? " from the " + c.measured_from : ""));
        agent.append(measured);
        if (c.window_rule) agent.append(paragraph(c.window_rule + "."));
      } else agent.append(paragraph("Context not known · " + c.reason));
      if (d.injected_bytes != null)
        agent.append(
          paragraph(
            "Cairn added " +
              d.injected_bytes +
              " bytes since the last compaction.",
          ),
        );
    } else {
      agent.append(
        paragraph(
          (c.reason ? c.reason + " · " : "") +
            (c.used > 100
              ? "over 100% used, as measured"
              : c.used + "% used, " + (100 - c.used) + "% left"),
        ),
      );
      const bar = node("div", "station-meter");
      bar.setAttribute("aria-label", "Context use with a mark at 90%");
      const fill = node("span");
      fill.style.width = Math.min(100, c.used) + "%";
      bar.append(fill);
      if (!c.reason) {
        agent.append(bar, paragraph("Limit: 90% used"));
      }
      const measured = paragraph(
        (c.used > 100 ? "over 100%" : c.used + "%") +
          " · " +
          d.used_tokens +
          " of " +
          d.window_tokens +
          " tokens · measured ",
      );
      const at = duration(c.at);
      at.title = when(c.at);
      measured.append(at, " ago" + (c.measured_from ? " from the " + c.measured_from : ""));
      agent.append(measured);
      // CAIRN-884: where the window size came from.
      if (c.window_source === "assumed")
        agent.append(
          paragraph(
            "Window size assumed" + (c.window_rule ? " by " + c.window_rule : "") + ".",
          ),
        );
      else if (c.window_source === "session")
        agent.append(paragraph("Window size from the session's own record."));
    }
    agent.append(
      paragraph(
        "Compactions: " +
          (c.compactions_unknown
            ? "unknown, the session's store keeps no count"
            : c.compactions == null
            ? "not known"
            : (c.partial ? "at least " : "") + c.compactions),
      ),
      heading("Agent"),
      paragraph(
        "Role: " +
          (d.role ||
            (d.member ? "not set" : "none, the agent is in no campaign")),
      ),
      ...identityRows(d.identity, true),
      paragraph("Subscription: " + (d.identity?.subscription || "not known")),
      paragraph(d.pane + (d.title ? " · " + d.title : "")),
    );
    const online = paragraph("Online for ");
    online.append(duration(d.started));
    agent.append(online);
    section(
      agent,
      "Helper conversations" +
        (d.helpers_known ? " (" + rows(d.helpers).length + ")" : ""),
      rows(d.helpers),
      d.helpers_known ? "None." : "Helper count not known.",
      (li, h) => li.append(h.label + " · " + h.state),
    );
    if (focus)
      Array.from(screen.querySelectorAll("[data-row]"))
        .find((b) => b.dataset.row === focus)
        ?.focus({ preventScroll: true });
    focusPart();
    ready();
  }
  return { ready, render, clear, clearBody };
}
