"use strict";

function factoryAttention({ el, node, set, age, time, state }) {
  const full = location.pathname === "/needs";
  const mobile = window.matchMedia("(max-width: 650px)");
  let list,
    preview,
    selected,
    bodyVersion = 0,
    selectionVersion = 0,
    opener,
    retry;
  let detail, bodyController, detailController;
  const detailCache = new Map();
  const panel = el("need-detail"),
    dialog = el("need-sheet"),
    desktop = el("detail-place");
  const rows = (value) => value || [];
  const hidePrefix = "cairn.swarm.hidden-alert.";
  function readHidden() {
    try {
      return new Set(Object.keys(localStorage)
        .filter((key) => key.startsWith(hidePrefix))
        .map((key) => key.slice(hidePrefix.length)));
    } catch {
      return new Set();
    }
  }
  let hidden = readHidden(), previewVersion, previewList, previewRequest;
  function redraw() {
    if (full && list) renderList(list);
    else if (preview) renderPlant(preview);
  }
  window.addEventListener("storage", (event) => {
    if (event.key === null || event.key.startsWith(hidePrefix)) {
      hidden = readHidden();
      redraw();
      if (full && detail) writeDetail(detail, false);
    }
  });
  function toggleAlert(row, hide) {
    try {
      if (hide) localStorage.setItem(hidePrefix + row.alert_id, "1");
      else localStorage.removeItem(hidePrefix + row.alert_id);
    } catch {
      notify("Could not save this browser preference.");
      return;
    }
    hidden = readHidden();
    redraw();
    if (detail) writeDetail(detail, false);
    notify(hide ? "Hidden on this browser. Agent work continues." : "Alert restored.");
    el("toggle-alert")?.focus({preventScroll: true});
  }
  const chosen = () => new URLSearchParams(location.search).get("row");
  const detailURL = (key) => "/needs?" + new URLSearchParams({ row: key });
  const since = (stamp) => (stamp ? age(Date.parse(stamp)) : "age unknown");
  function ageNode(stamp) {
    const value = node("time", "", since(stamp));
    value.dateTime = stamp;
    return value;
  }
  function link(text, href) {
    const a = node("a", "", text);
    a.href = href;
    return a;
  }
  function clearBody() {
    ++bodyVersion;
    bodyController?.abort();
    bodyController = null;
    el("message-body").replaceChildren();
  }
  function closeDetail(moveFocus = true) {
    ++selectionVersion;
    detailController?.abort();
    clearBody();
    selected = detail = retry = noticeKey = undefined;
    closeReply();
    if (dialog.open) dialog.close();
    desktop.append(panel);
    panel.hidden = true;
    el("need-description").replaceChildren();
    el("need-actions").replaceChildren();
    for (const a of document.querySelectorAll("[data-need][aria-current]"))
      a.removeAttribute("aria-current");
    if (moveFocus)
      (opener?.isConnected ? opener : el("needs-title")).focus({
        preventScroll: true,
      });
  }
  function placeDetail() {
    if (!selected) return;
    if (mobile.matches && !dialog.open) {
      dialog.append(panel);
      dialog.showModal();
      el("close-detail").focus();
    } else if (!mobile.matches && dialog.open) {
      dialog.close();
      desktop.append(panel);
    }
  }
  function selectLink(a, key) {
    a.dataset.need = key;
    if (chosen() === key && full) a.setAttribute("aria-current", "true");
    if (!full) return;
    a.onclick = (e) => {
      if (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      opener = e.currentTarget;
      history.pushState(null, "", detailURL(key));
      loadDetail(true);
    };
  }
  function rowView(row) {
    const li = node("li", "need-row");
    li.dataset.kind = row.kind;
    const a = link("", detailURL(row.key));
    selectLink(a, row.key);
    a.append(
      node("strong", "need-kind", row.kind),
      node("span", "need-name", row.title),
    );
    li.append(a);
    const meta = node("span", "need-meta");
    const parts = [
      row.line,
      row.agent,
      row.since ? ageNode(row.since) : null,
      row.waiting ? row.waiting + " waiting" : null,
    ].filter(Boolean);
    parts.forEach((part, i) => {
      if (i) meta.append(" · ");
      meta.append(part);
    });
    li.append(meta);
    const action = link(row.action, row.url || detailURL(row.key));
    if (!row.url) action.onclick = a.onclick;
    // The state of the row stands with its action, which is seen in full at
    // 1280 px and at 390 px; the meta column is cut or hidden.
    const status = row.owner_decision
      ? "waiting on decision from owner"
      : row.replied
        ? "replied, not yet acknowledged"
        : "";
    if (status) {
      const words = node("span", "need-handoff");
      words.append(action, " · " + status);
      li.append(words);
    } else {
      action.classList.add("need-handoff");
      li.append(action);
    }
    return li;
  }
  const gateCount = n => n + (n === 1 ? " gate" : " gates");
  function navCount(n) {
    for (const a of document.querySelectorAll("[data-needs-nav]"))
      set(a, "Needs you (" + n + ")");
  }
  function renderPlant(data) {
    preview = data;
    if (!data) return;
    // Plant normally receives four preview rows. Fetch the full list only
    // for a personalized view, once per change to the list.
    if (hidden.size && previewVersion !== data.list_version && previewRequest !== data.list_version) {
      const version = data.list_version;
      previewRequest = version;
      fetch("/api/swarm/needs").then(async (response) => {
        if (!response.ok) throw Error();
        const body = await response.json();
        if (preview?.list_version !== version) return;
        previewList = body.needs;
        previewVersion = version;
        renderPlant(preview);
      }).catch(() => {
        if (preview?.list_version === version)
          set(el("empty-needs"), "Showing the full queue. Browser preferences could not be applied.");
      }).finally(() => {
        if (previewRequest === version) previewRequest = undefined;
      });
    }
    let personalized = false;
    if (hidden.size && previewList && previewVersion === data.list_version) {
      const visible = rows(previewList.current).filter(r => !hidden.has(r.alert_id));
      const standing = rows(previewList.standing).filter(r => !hidden.has(r.alert_id));
      personalized = visible.length !== rows(previewList.current).length;
      data = {...data, rows: visible.slice(0, 4), count: visible.length,
        gates: visible.filter(r => r.gate).length, standing: standing.length,
        oldest: visible.map(r => r.since).filter(Boolean).sort((a, b) => Date.parse(a) - Date.parse(b))[0],
        other_gates: visible.slice(4).filter(r => r.gate).map(r => r.title)};
    }
    navCount(data.count);
    el("plant-attention").hidden = false;
    el("unanswered").hidden = false;
    set(
      el("need-figure"),
      data.count +
        (data.count === 1 ? " needs you · " : " need you · ") +
        gateCount(data.gates) + " · " +
        data.waiting +
        (personalized ? " waiting across all rows" : " waiting"),
    );
    const oldest = el("need-oldest");
    oldest.replaceChildren();
    if (data.oldest) oldest.append("Oldest ", ageNode(data.oldest));
    const limit = mobile.matches ? 2 : 4,
      shown = rows(data.rows).slice(0, limit);
    const names = rows(data.rows)
      .slice(limit)
      .filter((r) => r.gate)
      .map((r) => r.title)
      .concat(rows(data.other_gates));
    const focusKey = document.activeElement?.dataset.need;
    el("plant-need-rows").replaceChildren(...shown.map(rowView));
    if (focusKey)
      [...el("plant-need-rows").querySelectorAll("[data-need]")]
        .find((a) => a.dataset.need === focusKey)?.focus({ preventScroll: true });
    const more = data.count - shown.length - names.length;
    const words = [];
    if (names.length)
      words.push(names.length + " more gates: " + names.join(", "));
    if (more) words.push(more + " other current rows");
    set(el("need-more"), words.join(" · "));
    el("need-more").hidden = !words.length;
    set(el("plant-standing"), data.standing + " standing rows");
    el("plant-standing").hidden = !data.standing;
    set(el("empty-needs"), shown.length ? "" : "Nothing needs you.");
    set(el("pair-heading"), "Unanswered requests (" + data.unanswered + " total)");
    const pairRows = rows(data.pairs).map((p) => {
      const li = node("li");
      li.append(
        /^agent-[0-9]+$/.test(p.sender)
          ? link(p.sender, "/agent/" + p.sender)
          : node("span", "", p.sender),
        document.createTextNode(" → " + p.recipient + " · no reply for "),
        ageNode(p.since),
      );
      return li;
    });
    if (!pairRows.length)
      pairRows.push(node("li", "", data.unanswered
        ? "No online agent is waiting for a reply to its request."
        : "No request is without a reply."));
    el("pair-order").hidden = !rows(data.pairs).length;
    el("pair-rows").replaceChildren(...pairRows);
  }
  function renderList(data) {
    list = data;
    el("view").hidden = false;
    el("needs-screen").hidden = false;
    const current = rows(data.current).filter(r => !hidden.has(r.alert_id)),
      standing = rows(data.standing).filter(r => !hidden.has(r.alert_id)),
      dismissed = [...rows(data.current), ...rows(data.standing)].filter(r => hidden.has(r.alert_id));
    el("hidden-alerts").hidden = !dismissed.length;
    set(el("hidden-count"), "Hidden on this browser (" + dismissed.length + ")");
    el("hidden-rows").replaceChildren(...dismissed.map(rowView));
    navCount(current.length);
    set(
      el("needs-title"),
      current.length +
        (current.length === 1 ? " row needs you · " : " rows need you · ") +
        gateCount(current.filter(r => r.gate).length) + " · " +
        data.waiting +
        (data.waiting === 1 ? " agent waits" : " agents wait") +
        (current.length !== rows(data.current).length ? " across all rows" : ""),
    );
    set(
      el("needs-panes"),
      data.panes !== "live"
        ? "Pane state is unavailable. Your turn rows may be missing."
        : "",
    );
    const items = [];
    let group;
    for (const row of current) {
      if (group !== row.group) {
        group = row.group;
        const h = node("li", "need-section");
        h.append(node("h3", "", group));
        items.push(h);
      }
      items.push(rowView(row));
    }
    if (!items.length) items.push(node("li", "", "Nothing needs you."));
    const focusKey = document.activeElement?.dataset.need;
    el("need-list").replaceChildren(...items);
    el("standing-rows").replaceChildren(...standing.map(rowView));
    el("standing").hidden = !standing.length;
    set(el("standing-count"), standing.length + " standing rows");
    if (location.hash === "#standing") el("standing").open = true;
    const target = [...el("needs-screen").querySelectorAll("[data-need]")].find(
      (n) => n.dataset.need === (focusKey || selected),
    );
    if (target && focusKey) target.focus({ preventScroll: true });
    if (target && selected) opener = target;
    loadDetail();
  }
  function button(text, fn) {
    const b = node("button", "", text);
    b.type = "button";
    b.onclick = fn;
    return b;
  }
  function writeDetail(d, preserveBody) {
    if (
      d &&
      detail &&
      JSON.stringify(d) === JSON.stringify(detail) &&
      preserveBody
    ) {
      ready();
      return;
    }
    const focus = panel.contains(document.activeElement)
      ? document.activeElement.id
      : "";
    detail = d;
    // An outcome stays until the owner selects another row.
    if (selected !== noticeKey) set(el("detail-notice"), "");
    set(el("detail-title"), d?.row.title || "This row has cleared");
    const info = el("need-description"),
      actions = el("need-actions");
    info.replaceChildren();
    actions.replaceChildren();
    if (!d) {
      clearBody();
      closeReply();
      return;
    }
    info.append(node("p", "", d.text));
    for (const waiter of rows(d.waiters))
      info.append(node("p", "", waiter.agent + " · " + waiter.reason));
    if (d.request_group) {
      const recipients = rows(d.recipients);
      info.append(
        node(
          "p",
          "",
          d.request_group +
            " · " +
            recipients.filter((x) => x.replied).length +
            " of " +
            recipients.length +
            " replied",
        ),
      );
    }
    for (const member of rows(d.recipients)) {
      const text = member.replied
        ? "replied " + time(Date.parse(member.replied))
        : "no reply yet";
      info.append(
        node(
          "p",
          "",
          member.recipient +
            " · " +
            text +
            (member.cancelled ? " · cancelled" : "") +
            (member.replied && member.recipient === "You" && d.row.kind === "Sent to you"
              ? " · not yet acknowledged"
              : ""),
        ),
      );
    }
    for (const [kind, n] of Object.entries(d.other_replies || {}))
      info.append(node("p", "", n + " " + kind + " replies"));
    if (d.members) {
      const ul = node("ul");
      ul.append(...d.members.map(rowView));
      info.append(ul);
    }
    if (selected !== replyKey) closeReply();
    if (rows(d.open_requests).length) {
      info.append(node("h3", "", d.row.members ? "Open requests in these inboxes" : "Open requests in this inbox"));
      const ul = node("ul", "need-open");
      for (const o of d.open_requests) {
        const li = node("li");
        li.append(
          "Request from " + o.from + " to " + o.to + " · ",
          ageNode(o.since),
          " ",
        );
        const b = button("Cancel this request", () => openCancel(o));
        b.dataset.cancel = o.id;
        // writeDetail restores the focus by id after a fresh detail.
        b.id = "cancel-" + o.id;
        b.dataset.held = o.reason ? "true" : "false";
        b.disabled = !!o.reason || !state().ready;
        li.append(b);
        if (o.reason) li.append(" ", node("span", "", o.reason));
        ul.append(li);
      }
      info.append(ul);
    }
    if (d.row.kind === "Sent to you") {
      if (d.reply) {
        const reply = button("Reply", openReply);
        reply.id = "reply-request";
        reply.disabled = !!d.reply.reason;
        actions.append(reply);
        if (d.reply.reason) actions.append(node("span", "", d.reply.reason));
      }
      const read = button("Read message", openMessage);
      read.id = "read-message";
      actions.append(read);
      const ack = button("Acknowledge", acknowledge);
      ack.id = "ack-delivery";
      actions.append(ack);
      actions.append(node("span", "reason", d.refusal || ""));
      if (d.next) {
        const next = link("Open next delivery", detailURL(d.next));
        selectLink(next, d.next);
        actions.append(next);
      }
      ready();
    } else if (d.row.kind === "Stalled" && !d.row.url && /^agent-[0-9]+$/.test(d.row.agent)) {
      actions.append(link("Inspect inbox", "/agent/" + d.row.agent + "#station-inbox"));
    } else {
      actions.append(
        d.row.url ? link(d.row.action, d.row.url) : node("p", "", d.row.action),
      );
    }
    if (list && [...rows(list.current), ...rows(list.standing)].some(r => r.alert_id === d.row.alert_id)) {
      const hide = !hidden.has(d.row.alert_id);
      const toggle = button(hide ? "Hide on this browser" : "Restore alert", () => toggleAlert(d.row, hide));
      toggle.id = "toggle-alert";
      actions.append(toggle);
    }
    if (!preserveBody) clearBody();
    if (focus) el(focus)?.focus({ preventScroll: true });
  }
  async function loadDetail(open = false) {
    const key = chosen();
    if (!key) {
      if (selected) closeDetail();
      return;
    }
    const changed = key !== selected;
    if (changed) {
      closeDetail(false);
      selected = key;
      const cached = detailCache.get(key);
      if (cached) writeDetail(cached, false);
      else {
        set(el("detail-title"), "Reading row detail");
        set(el("detail-notice"), "");
      }
      opener = [...el("needs-screen").querySelectorAll("[data-need]")].find(
        (a) => a.dataset.need === key,
      );
    }
    panel.hidden = false;
    placeDetail();
    if (open && !mobile.matches)
      el("detail-title").focus({ preventScroll: true });
    for (const a of document.querySelectorAll("[data-need]")) {
      if (a.dataset.need === key) a.setAttribute("aria-current", "true");
      else a.removeAttribute("aria-current");
    }
    detailController?.abort();
    detailController = new AbortController();
    const version = ++selectionVersion;
    try {
      const res = await fetch(
        "/api/swarm/needs/detail?" + new URLSearchParams({ key }),
        { signal: detailController.signal },
      );
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (!res.ok && res.status !== 404) throw Error();
      const d = res.ok ? await res.json() : null;
      if (version === selectionVersion && selected === key) {
        if (d) detailCache.set(key, d);
        else detailCache.delete(key);
        writeDetail(d, !changed);
      }
    } catch (e) {
      if (e.name !== "AbortError" && version === selectionVersion) {
        noticeKey = undefined;
        set(el("detail-notice"), "Detail not readable.");
      }
    }
  }
  async function openMessage() {
    const key = selected;
    clearBody();
    bodyController = new AbortController();
    const v = bodyVersion;
    try {
      const res = await fetch(
        "/api/swarm/needs/message?" + new URLSearchParams({ key }),
        { signal: bodyController.signal },
      );
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (!res.ok) throw Error();
      const data = await res.json();
      if (v !== bodyVersion || key !== selected) return;
      const readBody = data.withheld
        ? "Text withheld"
        : data.body + (data.truncated ? "\nMessage cut at 16 KiB." : "");
      set(el("message-body"), readBody);
    } catch (e) {
      if (v === bodyVersion) set(el("message-body"), "Message not readable.");
    }
  }
  function ready() {
    for (const control of el("need-description").querySelectorAll("button[data-cancel]"))
      control.disabled = control.dataset.held === "true" || !state().ready;
    const b = el("ack-delivery");
    if (!b) return;
    b.disabled = !detail?.head || !state().ready;
    const reason = el("need-actions").querySelector(".reason");
    if (reason)
      set(
        reason,
        detail?.refusal ||
          (state().ready ? "" : "Waiting for a fresh store read"),
      );
  }
  async function acknowledge() {
    const key = selected,
      epoch = state();
    if (!detail?.head || !epoch.ready) return;
    const b = el("ack-delivery");
    b.disabled = true;
    if (!retry) retry = crypto.randomUUID();
    try {
      const session = await fetch("/api/auth/session");
      const auth = await session.json();
      if (!auth.authenticated) {
        clearBody();
        location.reload();
        return;
      }
      if (key !== selected) return;
      const res = await fetch("/api/swarm/needs/acknowledge", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": auth.csrf_token,
        },
        body: JSON.stringify({
          key,
          request_id: retry,
          stream: epoch.stream,
          window: epoch.window,
        }),
      });
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (key !== selected) return;
      if (res.ok) {
        detailCache.delete(key);
        clearBody();
        retry = undefined;
        writeDetail(null, false);
        notify("Acknowledged.");
      } else if (res.status === 409) {
        const conflict = await res.json();
        if (key !== selected) return;
        const notice = el("detail-notice");
        set(notice, "The inbox changed.");
        if (conflict.next) {
          const next = link("Open next delivery", detailURL(conflict.next));
          selectLink(next, conflict.next);
          notice.append(" ", next);
        } else {
          await loadDetail();
        }
      } else throw Error();
    } catch {
      if (key === selected) {
        set(
          el("detail-notice"),
          "Acknowledgement unconfirmed. Retry to check it.",
        );
        ready();
      }
    }
  }
  // Reply (owner decision 3): one response to this request. The delivery
  // stays in the inbox until it is acknowledged, in order (AC-94). The form
  // lives beside the actions, so a fresh detail keeps the draft.
  let replyKey, replyRetry, noticeKey;
  // An outcome stays until another row is selected or a new action starts.
  function notify(text) {
    noticeKey = selected;
    set(el("detail-notice"), text);
  }
  function clearNotice() {
    noticeKey = undefined;
    set(el("detail-notice"), "");
  }
  // A refusal the server answered in words; anything else gets fixed text.
  class Refusal extends Error {}
  function closeReply() {
    el("need-reply")?.remove();
    el("need-cancel")?.remove();
    replyKey = undefined;
  }
  // Cancel one pending request in a stalled or stopped inbox:
  // a preview of that one delivery, then the confirmation with a reason.
  let cancelRetry;
  async function openCancel(o) {
    closeReply();
    clearNotice();
    replyKey = selected;
    const key = selected,
      epoch = state();
    const form = node("form", "need-reply");
    form.id = "need-cancel";
    const status = node("p", "reason");
    status.setAttribute("role", "status");
    el("need-actions").after(form);
    form.append(node("p", "", "Reading the preview of this delivery…"), status);
    const params = new URLSearchParams({ key, delivery: o.id, stream: epoch.stream, window: epoch.window });
    try {
      const res = await fetch("/api/swarm/needs/cancel-preview?" + params);
      if (res.status === 401) {
        location.reload();
        return;
      }
      const p = await res.json().catch(() => ({}));
      if (key !== selected || form !== el("need-cancel")) return;
      if (!res.ok) throw new Refusal(p.error || "This request is unavailable.");
      showCancel(form, o, p);
    } catch (e) {
      if (form === el("need-cancel"))
        set(status, e instanceof Refusal ? e.message : "The preview could not be read. Try again.");
    }
  }
  function showCancel(form, o, p, message) {
    form.replaceChildren();
    const line = (text) => form.append(node("p", "", text));
    line("Cancel this request to " + p.recipient + " · " + p.state);
    line("Delivery " + p.target);
    line("Other deliveries: " + (rows(p.siblings).join(", ") || "none"));
    line("Direct reply waits that keep waiting: " + p.direct_waits);
    if (p.group)
      line(
        "Group " + p.group + " · " + p.responded + " of " + p.expected + " replied · " +
          (p.counted ? "this reply counts" : "no counted reply from this recipient"),
      );
    const status = node("p", "reason");
    status.setAttribute("role", "status");
    if (message) set(status, message);
    const cancel = button("Close", () => {
      closeReply();
      el("need-description").querySelector(`[data-cancel="${o.id}"]`)?.focus();
    });
    if (!p.available) {
      line("Unavailable: " + (p.refusal || p.state));
      form.append(cancel, status);
      cancel.focus();
      return;
    }
    const wrap = node("label", "", "Reason");
    const reason = node("input");
    reason.required = true;
    wrap.append(reason);
    const send = node("button", "", "Confirm cancellation");
    send.type = "submit";
    form.append(wrap, send, cancel, status);
    form.onsubmit = (e) => {
      e.preventDefault();
      confirmCancel(form, o, p, reason.value, status, send);
    };
    reason.focus();
  }
  async function confirmCancel(form, o, p, reason, status, send) {
    const key = selected,
      epoch = state();
    const length = Array.from(reason.trim()).length;
    if (length < 8 || length > 4000) {
      set(status, "Enter a cancellation reason of 8 to 4,000 characters.");
      return;
    }
    if (!epoch.ready) {
      set(status, "Waiting for a fresh store read");
      return;
    }
    // A retry of the same confirmation reuses its ID and reads the outcome.
    const intent = JSON.stringify([key, o.id, p.preview_token, reason]);
    if (cancelRetry?.intent !== intent)
      cancelRetry = { intent, id: crypto.randomUUID() };
    send.disabled = true;
    try {
      const session = await fetch("/api/auth/session");
      const auth = await session.json();
      if (!auth.authenticated) {
        location.reload();
        return;
      }
      const res = await fetch("/api/swarm/needs/cancel", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": auth.csrf_token },
        body: JSON.stringify({
          key,
          delivery: o.id,
          request_id: cancelRetry.id,
          stream: epoch.stream,
          window: epoch.window,
          reason,
          preview_token: p.preview_token,
        }),
      });
      if (res.status === 401) {
        location.reload();
        return;
      }
      const d = await res.json().catch(() => ({}));
      if (key !== selected || form !== el("need-cancel")) return;
      if (res.status === 409 && d.preview) {
        showCancel(form, o, d.preview, d.error);
        return;
      }
      if (!res.ok) throw new Refusal(d.error || "Cancellation refused.");
      cancelRetry = undefined;
      closeReply();
      detailCache.delete(key);
      await loadDetail();
      if (key !== selected) return;
      notify(
        {
          cancelled: "Cancelled.",
          cancel_pending: "Cancel pending.",
          already_terminal: "This delivery already ended.",
        }[d.outcome] || d.outcome,
      );
      el("detail-title").focus({ preventScroll: true });
    } catch (e) {
      if (key === selected)
        set(status, e instanceof Refusal ? e.message : "Cancellation unconfirmed. Confirm again to check it.");
    } finally {
      send.disabled = false;
    }
  }
  function openReply() {
    closeReply();
    clearNotice();
    replyKey = selected;
    const form = node("form", "need-reply");
    form.id = "need-reply";
    const field = (label, tag) => {
      const wrap = node("label", "", label);
      const input = node(tag);
      input.required = true;
      wrap.append(input);
      form.append(wrap);
      return input;
    };
    form.append(
      node("p", "", "Reply to " + (detail?.row.agent || "the sender") +
        ". It names this request as its cause. The delivery stays in your inbox until you acknowledge it."),
    );
    const summary = field("Summary", "input");
    summary.maxLength = 280;
    const body = field("Message", "textarea");
    const send = node("button", "", "Send reply");
    send.type = "submit";
    const cancel = button("Cancel", () => {
      closeReply();
      el("reply-request")?.focus();
    });
    const status = node("p", "reason");
    status.setAttribute("role", "status");
    form.append(send, cancel, status);
    form.onsubmit = (e) => {
      e.preventDefault();
      sendReply(summary.value, body.value, status, send);
    };
    el("need-actions").after(form);
    summary.focus();
  }
  async function sendReply(summary, body, status, send) {
    const key = selected,
      epoch = state();
    if (!summary.trim() || !body.trim()) {
      set(status, "Enter a summary and a message.");
      return;
    }
    if (new TextEncoder().encode(summary).length > 280) {
      set(status, "Shorten the summary to 280 UTF-8 bytes.");
      return;
    }
    if (!epoch.ready) {
      set(status, "Waiting for a fresh store read");
      return;
    }
    // A retry of the same words reuses its ID and gets the first result.
    const intent = JSON.stringify([key, summary, body]);
    if (replyRetry?.intent !== intent)
      replyRetry = { intent, id: crypto.randomUUID() };
    send.disabled = true;
    try {
      const session = await fetch("/api/auth/session");
      const auth = await session.json();
      if (!auth.authenticated) {
        clearBody();
        location.reload();
        return;
      }
      const res = await fetch("/api/swarm/needs/reply", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": auth.csrf_token,
        },
        body: JSON.stringify({
          key,
          request_id: replyRetry.id,
          stream: epoch.stream,
          window: epoch.window,
          summary,
          body,
        }),
      });
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (key !== selected) return;
      if (res.ok) {
        replyRetry = undefined;
        closeReply();
        detailCache.delete(key);
        await loadDetail();
        if (key !== selected) return;
        notify("Replied. The delivery stays in your inbox until you acknowledge it.");
        el("detail-title").focus({ preventScroll: true });
        return;
      }
      const refusal = await res.json().catch(() => ({}));
      set(status, refusal.error || "Reply refused.");
      if (res.status === 409) {
        detailCache.delete(key);
        await loadDetail();
      }
    } catch {
      if (key === selected)
        set(status, "Reply unconfirmed. Send again to check it.");
    } finally {
      send.disabled = false;
    }
  }
  function dismiss() {
    history.replaceState(null, "", "/needs");
    closeDetail();
  }
  el("close-detail").onclick = dismiss;
  dialog.addEventListener("keydown", (e) => {
    if (e.key !== "Tab") return;
    const targets = [...dialog.querySelectorAll("button:enabled,a[href]")];
    const first = targets[0],
      last = targets.at(-1);
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last?.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first?.focus();
    }
  });
  dialog.addEventListener("cancel", (e) => {
    e.preventDefault();
    dismiss();
  });
  window.addEventListener("popstate", () => {
    if (full && list) loadDetail();
  });
  window.addEventListener("pagehide", () => closeDetail(false));
  mobile.addEventListener("change", () => {
    placeDetail();
    if (preview) renderPlant(preview);
  });
  return { full, renderPlant, renderList, ready, clearBody };
}
