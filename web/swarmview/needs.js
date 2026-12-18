"use strict";

function factoryAttention({ el, node, set, age, time, state }) {
  const full = location.pathname === "/needs";
  const mobile = window.matchMedia("(max-width: 760px)");
  let list,
    preview,
    selected,
    bodyVersion = 0,
    selectionVersion = 0,
    opener,
    retry;
  let detail, bodyController, detailController, pendingDetail, sourceOpener;
  let evidenceIndex, indexRequest, plantList, plantListVersion, plantListRequest;
  let evidenceCheckAt = 0;
  let previewsInvalid = false;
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
  let hidden = readHidden(), preferenceKey, preferences = {};
  let connection = { phase: "reading" }, wakeAt;
  const deskPrefix = "cairn.swarm.decision-desk.";
  const endedDeferrals = new Map();
  const filters = el("desk-filters");
  const sections = new Set(["#desk-maintenance", "#standing", "#desk-deferred"]);

  function readPreferences() {
    try {
      const saved = preferenceKey && JSON.parse(localStorage.getItem(preferenceKey));
      return saved && typeof saved === "object" ? saved : {};
    } catch {
      return {};
    }
  }
  function scopePreferences(scope) {
    const next = scope?.principal && scope?.collection && scope?.generation != null
      ? deskPrefix + JSON.stringify([scope.principal, scope.collection, scope.generation])
      : undefined;
    if (next !== preferenceKey) {
      pendingReplies.clear();
      recordedReplies.clear();
      invalidatePreview();
      preferenceKey = next;
      preferences = readPreferences();
      endedDeferrals.clear();
    }
  }
  function savePreferences(next) {
    if (!preferenceKey) return false;
    try {
      localStorage.setItem(preferenceKey, JSON.stringify(next));
      preferences = next;
      return true;
    } catch {
      return false;
    }
  }
  function redraw() {
    if (full && list) renderList(list, { reloadDetail: false });
    else if (preview) renderPlant(preview);
  }
  window.addEventListener("storage", (event) => {
    if (event.key === null || event.key === preferenceKey || event.key.startsWith(hidePrefix)) {
      hidden = readHidden();
      preferences = readPreferences();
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
  function detailURL(key) {
    const params = new URLSearchParams(full ? location.search : "");
    params.delete("source");
    if (key) params.set("row", key);
    else params.delete("row");
    const hash = full && sections.has(location.hash) ? location.hash : "";
    return "/needs" + (params.size ? "?" + params : "") + hash;
  }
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
    sourceOpener = undefined;
    el("message-body").replaceChildren();
    el("desk-source-reader").hidden = true;
    panel.classList.remove("desk-reading-source");
  }
  function closeDetail(moveFocus = true) {
    ++selectionVersion;
    detailController?.abort();
    clearBody();
    selected = detail = retry = noticeKey = pendingDetail = undefined;
    el("desk-detail-update").hidden = true;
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
      (panel.classList.contains("desk-reading-source") ? el("desk-source-heading") : el("close-detail")).focus();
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
      node("span", "need-name", title(row)),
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
  // CAIRN-894: a "Sent to you" row names what the message is about, from
  // its envelope or the request it answers, when the server has it.
  const title = (row) =>
    row.question || (row.about ? row.title + ": " + row.about : row.title);
  const issueKey = (row) => row.issue_id || row.key;
  const paintedRows = new WeakMap();
  const due = (row) => Date.parse(row.due_at);
  const objectiveName = (row) => row.objective || "Objective unknown";
  const decisions = (data) => data.decisions ? rows(data.decisions.rows)
    : rows(data.current || data.rows).filter(row => row.owner_decision === true);
  const decisionCount = (data) => data.decisions?.count ?? decisions(data).length;
  const utc = new Intl.DateTimeFormat(undefined, {
    dateStyle: "medium", timeStyle: "short", timeZone: "UTC",
  });
  function cutoff(stamp) {
    const ms = Date.parse(stamp);
    if (!Number.isFinite(ms)) return node("span", "desk-cutoff", "No cutoff supplied");
    const label = node("time", "desk-cutoff desk-clock", utc.format(ms) + " UTC");
    label.dateTime = stamp;
    return label;
  }
  function decisionRow(row) {
    const li = node("li", "need-row desk-decision");
    const a = link(title(row), detailURL(row.key));
    selectLink(a, row.key);
    const meta = node("span", "desk-meta", objectiveName(row) + " · " + (row.work_owner || "Work owner unknown"));
    li.append(a, cutoff(row.due_at));
    if (row.consequence) li.append(node("p", "desk-consequence", row.consequence));
    li.append(meta);
    return li;
  }
  function updateRows(id, items, render, fallback) {
    const target = el(id);
    const signature = JSON.stringify(items);
    if (paintedRows.get(target) === signature) return;
    paintedRows.set(target, signature);
    const active = document.activeElement;
    const key = target.contains(active) && active.dataset.need;
    target.replaceChildren(...items.map(render));
    if (key) {
      const next = [...target.querySelectorAll("[data-need]")].find(a => a.dataset.need === key);
      (next || fallback)?.focus({ preventScroll: true });
    }
  }
  function deferralEnd(row, saved) {
    if (saved.until <= Date.now()) return "The reminder is due.";
    if (row.decision_owner !== saved.owner) return "The reminder ended because the decision owner changed.";
    if (Number.isFinite(due(row)) && (saved.due == null || due(row) < saved.due))
      return "The reminder ended because the cutoff moved earlier.";
    const issue = rows(evidenceIndex?.issues).find(issue => issue.key === row.key);
    if (issue?.state === "reopened" && issue.revision !== saved.failedCheck)
      return "The reminder ended because a check reopened this issue.";
  }
  function deferral(row) {
    const saved = preferences.deferred?.[issueKey(row)];
    if (saved && !deferralEnd(row, saved)) return saved;
  }
  function reconcileDeferrals(items) {
    const deferred = { ...preferences.deferred };
    let changed = false;
    for (const row of items) {
      const key = issueKey(row);
      const saved = deferred[key];
      const reason = saved && deferralEnd(row, saved);
      if (reason) {
        changed = true;
        endedDeferrals.set(key, reason);
        delete deferred[key];
      }
    }
    if (changed) savePreferences({ ...preferences, deferred });
  }
  function scheduleDeferrals(items) {
    clearTimeout(wakeAt);
    const next = Math.min(...items.map(row => deferral(row)?.until ?? Infinity));
    if (Number.isFinite(next))
      wakeAt = setTimeout(redraw, Math.max(0, next - Date.now()));
  }
  function formatCount(count) {
    return count + (count === 1 ? " decision needs you" : " decisions need you");
  }
  function coverage(data) {
    if (connection.phase !== "live") return connection.phase;
    return data?.decisions?.coverage || "partial";
  }
  function updateDeskStatus() {
    const data = full ? list : preview;
    const phase = coverage(data);
    const total = data && decisionCount(data);
    const heading = el(full ? "needs-title" : "need-figure");
    if (!heading || heading.closest("[hidden]")) return;
    const hero = el(full ? "needs-hero" : "plant-desk-hero");
    const projectionRead = Date.parse(data?.decisions?.read_at);
    const stamp = connection.observedAt ?? (Number.isFinite(projectionRead) ? projectionRead : undefined);
    const scoped = "Operator decisions in this collection";
    const lastRead = stamp ? (phase === "complete" ? " · Read " : " · Last successful read ") + utc.format(stamp) + " UTC" : "";
    const complete = phase === "complete";
    const lastKnown = data && ["disconnected", "failed", "reading"].includes(phase);
    const label = lastKnown ? "Last known decisions" : ({
      reading: "Reading current decisions",
      failed: "Decisions could not be read",
      disconnected: "Decision desk disconnected",
      partial: total ? "At least " + formatCount(total) : "Decision coverage is incomplete",
      complete: total ? formatCount(total) : "No decisions need you",
    })[phase] || "Decision coverage is incomplete";
    set(heading, label);
    hero.dataset.tone = complete ? (total ? "attention" : "quiet") : "uncertain";
    const coverageNote = ({
      partial: "Some decision sources are unavailable.",
      failed: "The current decision read failed.",
      disconnected: "Disconnected. Live actions require a fresh read.",
      reading: "Waiting for a current read.",
    })[phase] || "";
    set(el(full ? "needs-coverage" : "plant-desk-coverage"),
      [scoped + lastRead, coverageNote, lastKnown && total ? formatCount(total) + " as of that read." : ""].filter(Boolean).join(" "));
    hero.querySelector(".desk-retry").hidden = !["disconnected", "failed", "partial"].includes(phase);
    for (const a of document.querySelectorAll("[data-needs-nav]"))
      set(a, complete && total ? "Needs you (" + total + ")" : "Needs you");
    if (!full && data) {
      const total = decisionCount(data);
      set(el("need-more"), total
        ? "See all " + total + (complete ? "" : " known") + (total === 1 ? " decision" : " decisions")
        : "Open decision queue");
    }
  }
  function showInitial() {
    el("view").hidden = false;
    el(full ? "needs-screen" : "plant-attention").hidden = false;
    updateDeskStatus();
  }
  function updateConnection(next) {
    const previous = connection.phase;
    connection = next;
    if (previous !== next.phase && next.phase !== "live") {
      invalidatePreview();
      indexRequest?.abort();
    }
    updateDeskStatus();
    if (next.phase === "live") refreshEvidenceIndex();
    const data = full ? list : preview;
    if (data && previous !== next.phase) {
      if (full) renderList(data, { reloadDetail: false });
      else renderPlant(data);
    }
  }
  function renderCommitments(id, data) {
    const panel = el(id);
    const commitments = rows(data.commitments);
    const lastKnown = commitments.length > 0 && connection.phase !== "live";
    const heading = node("h3", "", lastKnown ? "Last known commitments" : "Commitments");
    const items = node("ul", "desk-rows desk-commitments");
    for (const commitment of commitments) {
      const li = node("li");
      const name = commitment.title || commitment.objective;
      li.append(commitment.url ? link(name, commitment.url) : node("strong", "", name));
      li.append(cutoff(commitment.due_at), node("p", "desk-meta",
        [commitment.work_owner || "Work owner unknown", commitment.consequence].filter(Boolean).join(" · ")));
      items.append(li);
    }
    const empty = Array.isArray(data.commitments) && connection.phase === "live"
      ? "No commitments in this scope." : "Commitments are unavailable for this read.";
    const signature = JSON.stringify([commitments, empty, lastKnown]);
    if (paintedRows.get(panel) === signature) return;
    paintedRows.set(panel, signature);
    panel.replaceChildren(heading, commitments.length ? items : node("p", "desk-meta", empty));
    panel.hidden = false;
  }
  function renderPlant(data) {
    preview = data;
    if (!data) return;
    scopePreferences(data.decisions?.scope);
    const all = decisions(plantListVersion === data.list_version && plantList ? plantList : data);
    reconcileDeferrals(all);
    const active = all.filter(row => !deferral(row));
    const limit = mobile.matches ? 2 : 3;
    const shown = active.slice(0, limit);
    if (decisionCount(data) > all.length && (active.length < limit || preferences.review))
      readPlantList(data.list_version);
    scheduleDeferrals(all);
    el("plant-attention").hidden = false;
    el("plant-desk-content").hidden = false;
    el("unanswered").hidden = false;
    updateDeskStatus();
    set(el("empty-needs"), decisionCount(data) === 1 && shown.length === 1 ? title(shown[0]) : "");
    updateRows("plant-need-rows", shown, decisionRow, el("need-more"));
    set(el("plant-standing"), "Inbox and maintenance");
    renderCommitments("plant-commitments", data);
    refreshEvidenceIndex();
    renderDigest("plant-return", data);
    set(el("pair-heading"), "Unanswered requests (" + (data.unanswered || 0) + " total)");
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
        : "No request is without a reply in the last read."));
    el("pair-order").hidden = !rows(data.pairs).length;
    el("pair-rows").replaceChildren(...pairRows);
  }
  function readFilters() {
    return new URLSearchParams(location.search);
  }
  function filterOptions(name, items, selectedValue) {
    const element = filters.elements.namedItem(name);
    const values = [...new Set([...items, selectedValue].filter(Boolean))].sort((a, b) => a.localeCompare(b));
    const previous = [...element.options].slice(1).map(option => option.value);
    if (JSON.stringify(previous) !== JSON.stringify(values))
      element.replaceChildren(element.options[0], ...values.map(value => new Option(value, value)));
    element.value = selectedValue || "";
  }
  const ownerText = (row) => row.work_owner || "Work owner unknown";
  function filterDecisions(items) {
    const query = readFilters();
    const value = (name) => query.get(name) || "";
    for (const key of ["q", "status", "cutoff"]) {
      const input = filters.elements.namedItem(key);
      if (input !== document.activeElement) input.value = value(key);
    }
    filterOptions("owner", items.map(ownerText), value("owner"));
    filterOptions("objective", items.map(objectiveName), value("objective"));
    const term = value("q").trim().toLocaleLowerCase();
    return items.filter(row => {
      const deferred = Boolean(deferral(row));
      if (value("status") !== "all" && (value("status") === "deferred") !== deferred) return false;
      if (value("owner") && ownerText(row) !== value("owner")) return false;
      if (value("objective") && objectiveName(row) !== value("objective")) return false;
      if (value("cutoff") && (value("cutoff") === "known") !== Number.isFinite(due(row))) return false;
      return !term || [title(row), row.affected_object, row.decision_owner, ownerText(row), objectiveName(row)]
        .filter(Boolean).some(field => field.toLocaleLowerCase().includes(term));
    });
  }
  function applyFilterURL(params) {
    const search = params.toString();
    history.pushState(null, "", "/needs" + (search ? "?" + search : ""));
    if (list) renderList(list);
  }
  filters.onsubmit = (event) => {
    event.preventDefault();
    const params = new URLSearchParams();
    for (const [key, value] of new FormData(filters))
      if (value.trim()) params.set(key, value.trim());
    if (chosen()) params.set("row", chosen());
    applyFilterURL(params);
  };
  el("desk-clear-filters").onclick = (event) => {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    applyFilterURL(new URLSearchParams(chosen() ? { row: chosen() } : {}));
  };
  function renderDeferred(items) {
    const root = el("desk-deferred");
    root.hidden = !items.length;
    set(root.querySelector("summary"), "Deferred · " + items.length + " still unresolved");
    const ul = root.querySelector("ul");
    const signature = JSON.stringify(items.map(row => [row, deferral(row).until]));
    if (paintedRows.get(ul) === signature) return;
    paintedRows.set(ul, signature);
    const active = ul.contains(document.activeElement) && document.activeElement.dataset.need;
    ul.replaceChildren(...items.map(row => {
      const li = decisionRow(row);
      li.append(node("p", "desk-meta", "Revisit " + utc.format(deferral(row).until) + " UTC"));
      return li;
    }));
    if (active) [...ul.querySelectorAll("[data-need]")].find(link => link.dataset.need === active)?.focus({ preventScroll: true });
  }
  function openSection() {
    if (sections.has(location.hash)) {
      const target = el(location.hash.slice(1));
      target.open = true;
      if (target.id === "standing") el("desk-maintenance").open = true;
    }
  }
  function renderList(data, { reloadDetail = true } = {}) {
    list = data;
    scopePreferences(data.decisions?.scope);
    const all = decisions(data);
    reconcileDeferrals(all);
    const deferred = all.filter(row => deferral(row));
    const showing = filterDecisions(all);
    scheduleDeferrals(all);
    showInitial();
    el("decision-list").hidden = false;
    const known = coverage(data) !== "complete";
    set(el("desk-matches"), showing.length + " shown · " + decisionCount(data) + (known ? " known" : "") + " unresolved" +
      (deferred.length ? " · " + deferred.length + " deferred" : ""));
    set(el("desk-no-matches"), showing.length ? "" : all.length
      ? "No decisions match these filters."
      : known ? "No decisions were available in this read." : "No decisions need you in this scope.");
    updateRows("need-list", showing, decisionRow, el("needs-title"));
    renderDeferred(deferred);
    const human = new Set(all.map(row => row.key));
    const maintenance = rows(data.current).filter(row => !human.has(row.key));
    const standing = rows(data.standing).filter(row => !human.has(row.key));
    const dismissed = [...maintenance, ...standing].filter(row => hidden.has(row.alert_id));
    el("hidden-alerts").hidden = !dismissed.length;
    set(el("hidden-count"), "Hidden on this browser (" + dismissed.length + ")");
    updateRows("hidden-rows", dismissed, rowView, el("needs-title"));
    set(el("needs-panes"), data.panes !== "live"
      ? "Pane state is unavailable. Your turn rows may be missing." : "");
    updateRows("desk-maintenance-rows", maintenance.filter(row => !hidden.has(row.alert_id)), rowView, el("needs-title"));
    const visibleStanding = standing.filter(row => !hidden.has(row.alert_id));
    updateRows("standing-rows", visibleStanding, rowView, el("needs-title"));
    el("standing").hidden = !visibleStanding.length;
    set(el("standing-count"), visibleStanding.length + " standing rows");
    set(el("desk-maintenance").querySelector("summary"), "Inbox and maintenance (" + maintenance.length + " current)");
    openSection();
    renderCommitments("needs-commitments", data);
    refreshEvidenceIndex();
    renderDigest("needs-return", data);
    if (selected) {
      opener = [...el("needs-screen").querySelectorAll("[data-need]")].find(a => a.dataset.need === selected && !a.closest("details:not([open])")) || opener;
    }
    if (reloadDetail) loadDetail();
  }
  async function readPlantList(version) {
    if (!version || version === plantListVersion || version === plantListRequest || connection.phase !== "live") return;
    plantListRequest = version;
    try {
      const response = await fetch("/api/swarm/needs");
      if (!response.ok) return;
      const snapshot = (await response.json()).needs;
      if (preview?.list_version !== version || !snapshot?.decisions ||
          JSON.stringify(preview.decisions?.scope) !== JSON.stringify(snapshot.decisions.scope) ||
          JSON.stringify(preview.decisions?.rows?.map(row => row.key)) !==
            JSON.stringify(decisions(snapshot).slice(0, 3).map(row => row.key)) ||
          decisionCount(preview) !== decisionCount(snapshot)) return;
      plantList = snapshot;
      plantListVersion = version;
      renderPlant(preview);
    } catch {
      // Preserve the current preview and the full queue link if the extra read fails.
    } finally {
      if (plantListRequest === version) plantListRequest = undefined;
    }
  }
  function updateDigest() {
    const data = full ? list : preview;
    if (data) renderDigest(full ? "needs-return" : "plant-return", data);
  }
  async function refreshEvidenceIndex() {
    const data = full ? list : preview;
    if (indexRequest || connection.phase !== "live" || !data) return;
    const now = Date.now();
    if (now - evidenceCheckAt < 15_000) return;
    evidenceCheckAt = now;
    const request = new AbortController();
    indexRequest = request;
    try {
      const response = await fetch("/api/swarm/issue-evidence", { signal: request.signal });
      const value = response.ok ? await response.json() : null;
      if (indexRequest !== request) return;
      const prior = rows(evidenceIndex?.issues);
      const received = rows(value?.issues);
      evidenceIndex = { issues: value?.issues };
      if (full && selected) {
        const current = received.find(issue => issue.key === selected);
        const previous = prior.find(issue => issue.key === selected);
        if (JSON.stringify(current) !== JSON.stringify(previous)) loadDetail();
      }
      if (preferenceKey && preferences.deferred &&
          received.some(issue => issue.state === "reopened" && prior.find(previous => previous.key === issue.key)?.revision !== issue.revision))
        redraw();
    } catch (error) {
      if (error.name !== "AbortError") evidenceIndex = undefined;
    } finally {
      if (indexRequest === request) {
        indexRequest = undefined;
        updateDigest();
      }
    }
  }
  function observedDecisions(data) {
    if (!full && plantListVersion === data.list_version && plantList) return decisions(plantList);
    const items = decisions(data);
    return items.length === decisionCount(data) ? items : undefined;
  }
  function reviewableSnapshot(data) {
    const items = observedDecisions(data);
    if (!items || !preferenceKey || coverage(data) !== "complete") return;
    return {
      at: connection.observedAt || Date.now(),
      decisions: Object.fromEntries(items.map(row => [issueKey(row),
        { owner: row.decision_owner, due: row.due_at, workOwner: row.work_owner }])),
      evidence: Array.isArray(evidenceIndex?.issues) ? Object.fromEntries(
        evidenceIndex.issues.map(issue => [issue.issue_id, { state: issue.state, revision: issue.revision }])) : undefined,
    };
  }
  function materialChanges(data, checkpoint) {
    const items = observedDecisions(data) || [];
    const changes = new Map();
    for (const row of items) {
      const key = issueKey(row);
      const previous = Object.hasOwn(checkpoint.decisions, key) && checkpoint.decisions[key];
      const urgency = Number.isFinite(due(row)) &&
        (!previous?.due || due(row) < Date.parse(previous.due));
      const reason = !previous ? "Decision needs you"
        : row.decision_owner !== previous.owner ? "Decision owner changed"
        : urgency ? "Cutoff moved earlier"
        : row.work_owner !== previous.workOwner ? "Work owner changed" : "";
      if (reason) changes.set(row.key, { key: row.key, label: title(row), reason });
    }
    const evidenceStates = {
      reopened: "Check failed · decision reopened",
      verified: "Outcome verified",
      executed: "Execution recorded",
      instructed: "Instruction recorded",
    };
    if (checkpoint.evidence) {
      for (const issue of rows(evidenceIndex?.issues)) {
        const previous = checkpoint.evidence[issue.issue_id];
        const reason = evidenceStates[issue.state];
        if (!reason || (previous?.state === issue.state && issue.state !== "reopened") ||
            previous?.revision === issue.revision) continue;
        const existing = changes.get(issue.key);
        changes.set(issue.key, { key: issue.key, label: existing?.label || "Open issue", reason });
      }
    }
    return [...changes.values()];
  }
  function renderDigest(id, data) {
    const panel = el(id);
    const tag = node("h3", "", "Changes since review");
    const old = preferences.review;
    const snapshot = reviewableSnapshot(data);
    const changes = old && snapshot ? materialChanges(data, old) : [];
    const follow = rows(evidenceIndex?.issues).filter(issue => issue.state !== "open");
    const noChanges = !preferenceKey ? "Review history is unavailable for this scope."
      : !old ? "No review is saved for this scope on this device."
      : !snapshot ? "The current read is incomplete. The interval since your review is unknown."
      : changes.length ? changes.length + (changes.length === 1 ? " material change" : " material changes")
      : "No material change in the comparable reads.";
    const controls = [];
    const changeList = node("ul", "desk-change-list");
    const showAll = panel.dataset.all === "true";
    for (const change of changes.slice(0, showAll ? changes.length : 3)) {
      const item = node("li", "", change.reason + " · ");
      const a = link(change.label, detailURL(change.key));
      selectLink(a, change.key);
      item.append(a);
      changeList.append(item);
    }
    if (changes.length > 3) controls.push(button(showAll ? "Show fewer changes" : "See all changes", () => {
      panel.dataset.all = String(!showAll);
      renderDigest(id, data);
      el(id).querySelector("button")?.focus();
    }));
    if (snapshot) controls.push(button("Mark changes reviewed", () => {
      if (!savePreferences({ ...preferences, review: snapshot })) {
        const status = panel.querySelector("[role=status]");
        set(status, "Could not save this review on this device.");
        return;
      }
      renderDigest(id, data);
      const status = panel.querySelector("[role=status]");
      status.tabIndex = -1;
      status.focus();
    }));
    const status = node("p", "desk-meta", noChanges);
    status.setAttribute("role", "status");
    const signature = JSON.stringify([status.textContent, changes, follow, old?.at, snapshot?.decisions, snapshot?.evidence, showAll]);
    if (panel.dataset.rendered === signature) return;
    const focused = panel.contains(document.activeElement) ? document.activeElement.textContent : "";
    const open = panel.querySelector("details")?.open;
    panel.dataset.rendered = signature;
    panel.hidden = false;
    panel.replaceChildren(tag, status, changeList, ...controls);
    if (old && snapshot) panel.append(node("p", "desk-meta",
      "Compared with your review at " + utc.format(old.at) + " UTC. Events between reads may be missing."));
    if (follow.length) {
      const details = node("details");
      details.open = Boolean(open);
      details.append(node("summary", "", "Follow-through (" + follow.length + ")"));
      const items = node("ul", "desk-change-list");
      for (const issue of follow) {
        const item = node("li");
        const a = link({
          instructed: "Instruction recorded", executed: "Execution recorded", reopened: "Decision reopened",
          verified: "Outcome verified", unknown: "Outcome unknown",
        }[issue.state] || "Inspect issue", detailURL(issue.key));
        selectLink(a, issue.key);
        item.append(a);
        items.append(item);
      }
      details.append(items);
      panel.append(details);
    }
    if (focused) [...panel.querySelectorAll("button, a, summary")].find(control => control.textContent === focused)?.focus({ preventScroll: true });
  }
  function renderDeferral(row, actions) {
    if (!preferenceKey || !row.human_decision) return;
    const saved = deferral(row);
    const form = node("form", "desk-defer");
    const status = node("p", "desk-meta");
    status.setAttribute("role", "status");
    const update = (until) => {
      const deferred = { ...preferences.deferred };
      if (until) deferred[issueKey(row)] = {
        until, due: Number.isFinite(due(row)) ? due(row) : null,
        owner: row.decision_owner, failedCheck: rows(evidenceIndex?.issues)
          .find(issue => issue.key === row.key && issue.state === "reopened")?.revision,
      };
      else delete deferred[issueKey(row)];
      if (!savePreferences({ ...preferences, deferred })) {
        set(status, "Could not save a reminder. This decision stays in your current queue.");
        return;
      }
      endedDeferrals.delete(issueKey(row));
      redraw();
      writeDetail(detail, false);
      el("desk-deferral-control")?.focus({ preventScroll: true });
      notify(until ? "Deferred on this device. The decision stays unresolved." : "Reminder restored.");
    };
    const ended = endedDeferrals.get(issueKey(row));
    if (ended) form.append(node("p", "desk-meta", ended));
    if (saved) {
      const restore = button("Restore reminder", () => update());
      restore.id = "desk-deferral-control";
      form.append(node("p", "desk-meta", "Deferred until " + utc.format(saved.until) + " UTC"), restore);
    } else {
      const label = node("label", "", "Revisit at (local time)");
      const input = node("input");
      input.type = "datetime-local";
      input.required = true;
      if (Number.isFinite(due(row))) {
        const limit = new Date(due(row) - 60_000);
        input.max = new Date(limit.valueOf() - limit.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
      }
      const submit = node("button", "", "Defer on this device");
      submit.id = "desk-deferral-control";
      form.onsubmit = (event) => {
        event.preventDefault();
        const until = new Date(input.value).valueOf();
        if (!Number.isFinite(until) || until <= Date.now() || until >= due(row)) {
          set(status, "Choose a future reminder before the cutoff, when known.");
          return;
        }
        update(until);
      };
      label.append(input);
      form.append(label, submit);
    }
    form.append(status);
    actions.append(form);
  }
  function button(text, fn) {
    const b = node("button", "", text);
    b.type = "button";
    b.onclick = fn;
    return b;
  }
  function facts(entries) {
    const dl = node("dl", "desk-facts");
    for (const [name, value] of entries) {
      if (value === undefined || value === null || value === "") continue;
      const item = node("div");
      const fact = node("dd");
      fact.append(value);
      item.append(node("dt", "", name), fact);
      dl.append(item);
    }
    return dl;
  }
  function reviewFacts(row, issue) {
    return facts([
      ["Objective", issue?.objective || objectiveName(row)],
      ["Decision owner", row.decision_owner || "Decision owner unknown"],
      ["Work owner", row.work_owner || issue?.executor || ownerText(row)],
      ["Decision cutoff", cutoff(row.due_at)],
      ["Consequence", row.consequence || "Consequence not recorded"],
    ]);
  }
  async function readIssue(key, signal) {
    const response = await fetch("/api/swarm/issue-evidence?" + new URLSearchParams({ key }), { signal });
    if (response.status === 404) return null;
    if (!response.ok) throw Error("Issue evidence could not be read.");
    const value = await response.json();
    // A projection read time is independent of whether the selected issue changed.
    delete value.read_at;
    return value;
  }
  function premise(d) {
    const row = d?.row;
    return JSON.stringify([row?.key, row?.title, row?.decision_owner, row?.work_owner, row?.objective,
      row?.consequence, row?.due_at, d?.evidence?.issue_id, d?.evidence?.revision,
      d?.evidence?.state, d?.evidenceError, d?.reply]);
  }
  function updateDetail(d, preserveBody, force) {
    if (!force && detail && d && premise(detail) !== premise(d)) {
      if (pendingDetail && premise(pendingDetail) === premise(d)) return;
      pendingDetail = d;
      invalidatePreview();
      const current = detail.row;
      const next = d.row;
      const reason = current.due_at !== next.due_at ? "The cutoff changed."
        : current.decision_owner !== next.decision_owner ? "The decision owner changed."
        : d.evidence?.state === "reopened" ? "A failed check reopened the issue."
        : "New information is available for this issue.";
      set(el("desk-detail-update-text"), reason);
      el("desk-detail-update").hidden = false;
      return;
    }
    pendingDetail = undefined;
    el("desk-detail-update").hidden = true;
    writeDetail(d, preserveBody);
  }
  el("desk-apply-update").onclick = () => {
    if (pendingDetail) updateDetail(pendingDetail, true, true);
    el("detail-title").focus({ preventScroll: true });
  };
  function issueConditions(issue) {
    return [issue.condition, ...rows(issue.additional_conditions)].filter(Boolean);
  }
  function issueDirection(issue) {
    return [
      "Issue " + issue.issue_id,
      "Artifact " + issue.artifact + " · " + issue.artifact_revision,
      "Operation " + issue.operation,
      "Required conditions",
      ...issueConditions(issue).map(condition => "- " + condition),
      "Verifier " + issue.verifier,
    ].join("\n");
  }
  function renderEvidence(reply, issue, unavailable) {
    if (!issue && !unavailable) return;
    const section = node("section", "desk-evidence");
    section.append(node("h3", "", "Evidence"));
    if (unavailable) {
      section.append(node("p", "desk-meta", unavailable));
      reply.append(section);
      return;
    }
    section.append(facts([
      ["Artifact", issue.artifact], ["Artifact revision", issue.artifact_revision],
      ["Conditions", issueConditions(issue).join(" · ")], ["Operation", issue.operation],
      ["Executor", issue.executor], ["Verifier", issue.verifier],
    ]));
    const members = rows(issue.members);
    if (issue.request?.event_id) section.append(button("Inspect exact request source", event => openMessage(event, issue.request)));
    if (issue.coverage === "partial")
      section.append(node("p", "desk-meta", "Some source evidence is unavailable."));
    const comparison = node("div", "desk-comparison");
    const latest = kind => members.filter(member => member.kind === kind && member.current)
      .sort((a, b) => Date.parse(b.observed_at || b.recorded_at) - Date.parse(a.observed_at || a.recorded_at))[0];
    const check = issue.conflict ? sourceByEvent(issue.conflict.check_event_id) : latest("check");
    const claim = issue.conflict ? sourceByEvent(issue.conflict.claim_event_id) : latest("claim");
    if (issue.conflict && check && claim)
      section.append(node("p", "desk-meta", "The independent check and the agent claim disagree."));
    for (const member of [check, claim].filter(Boolean))
      comparison.append(evidenceSource(member, true));
    if (comparison.childElementCount) section.append(comparison);

    if (members.length) {
      const all = node("details");
      const list = node("ul", "desk-rows");
      all.append(node("summary", "", members.length + (members.length === 1 ? " linked observation" : " linked observations")));
      for (const member of members) {
        const item = node("li");
        item.append(evidenceSource(member));
        list.append(item);
      }
      all.append(list);
      section.append(all);
    } else section.append(node("p", "desk-meta", "No observations available for this issue."));
    reply.append(section);
    renderFollowThrough(reply, issue);
  }
  function evidenceSource(member, compact = false) {
    const card = node("article", "desk-evidence-source");
    const labels = { request: "Request", claim: "Agent claim", check: "Check", instruction: "Instruction", execution: "Execution", receipt: "Receipt" };
    const qualifications = {
      observed: "Attributable observation",
      retransmission: "Retransmission",
      superseded: "Superseded",
      observation: "Observation",
      outside_scope: "Outside the verified scope",
      uncertain_time: "Time ordering uncertain",
      attributed_claim: "Attributed claim",
      qualified_execution: "Qualified execution",
      unqualified_execution: "Execution report lacks qualifying evidence",
      qualified_check: "Qualified check",
      unqualified_check: "Check lacks qualifying evidence",
    };
    card.append(node("h4", "", labels[member.kind] || "Observation"));
    const reader = () => button("Read source", event => openMessage(event, member));
    if (compact) {
      card.append(node("p", "", member.result || "Result unavailable"));
      const by = node("p", "desk-meta", (member.producer || "Producer unknown") + " · ");
      const observed = member.observed_at || member.recorded_at;
      by.append(observed ? cutoff(observed) : "Time unknown");
      card.append(by);
      if (member.event_id) card.append(reader());
      return card;
    }
    card.append(facts([
      ["Producer", member.producer || "Producer unknown"],
      ["Observed", member.observed_at && cutoff(member.observed_at)],
      ["Recorded", member.recorded_at !== member.observed_at && member.recorded_at ? cutoff(member.recorded_at) : null],
      ["Artifact", member.artifact], ["Artifact revision", member.artifact_revision],
      ["Condition", member.condition], ["Method", member.method],
      ["Result", member.result], ["Qualification", qualifications[member.qualification]],
      ["Source", member.record?.record_id && member.record.record_id + " v" + member.record.version],
    ]));
    if (member.event_id) card.append(reader());
    return card;
  }
  function renderFollowThrough(target, issue) {
    const section = node("section", "desk-evidence");
    section.append(node("h3", "", "Instruction follow-through"));
    const states = node("ol", "desk-trace");
    const members = rows(issue.members);
    const execution = members.find(member => member.kind === "execution" && member.qualification === "qualified_execution");
    const check = members.find(member => member.kind === "check" && member.qualification === "qualified_check");
    for (const [label, description] of [
      ["Instruction", issue.instruction ? "Instruction recorded" : "Awaiting instruction"],
      ["Delivery", issue.custody?.state ? "Delivery " + issue.custody.state : "Awaiting delivery evidence"],
      ["Execution", execution || ["executed", "verified"].includes(issue.state)
        ? "Execution recorded" : "Awaiting qualified execution evidence"],
      ["Check", issue.state === "verified" ? "Outcome verified"
        : issue.state === "reopened" ? "Check failed · decision reopened"
        : check ? "Check recorded" : "Awaiting a qualifying check"],
    ]) {
      const item = node("li");
      item.append(node("strong", "", label), node("span", "", description));
      const source = { Instruction: issue.instruction, Execution: execution, Check: check }[label];
      if (source?.event_id) item.append(button("Read " + label.toLowerCase() + " source", event => openMessage(event, source)));
      if (label === "Delivery" && issue.custody?.delivery_id)
        item.append(node("span", "desk-meta", [issue.custody.recipient, issue.custody.delivery_id].filter(Boolean).join(" · ")));
      states.append(item);
    }
    section.append(states);
    if (execution?.event_id && issue.verifier && issue.coverage === "complete" && issue.state !== "verified")
      section.append(investigationRequest(issue, execution));
    target.append(section);
  }
  function investigationRequest(issue, execution) {
    const draft = node("details");
    draft.append(node("summary", "", "Prepare an investigation request"));
    const text = [
      "Please check the result of execution " + execution.event_id + " against the required conditions and report the observation.",
      issueDirection(issue),
    ].join("\n\n");
    const body = node("pre", "desk-reply-text", text);
    const status = node("p", "desk-meta");
    status.setAttribute("role", "status");
    const copy = button("Copy request text", async () => {
      try {
        await navigator.clipboard.writeText(text);
        set(status, "Request text copied.");
      } catch {
        set(status, "Select the request text to copy it.");
      }
    });
    const direct = /^agent-[0-9]+$/.test(issue.verifier);
    const target = link(direct ? "Open " + issue.verifier + "’s Station" : "Open agent directory",
      direct ? "/agent/" + issue.verifier + "#station-controls" : "/agents");
    draft.append(body, copy, " ", target, status);
    return draft;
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
    set(el("detail-title"), d ? title(d.row) : "This row has cleared");
    panel.classList.toggle("desk-issue", d?.row.human_decision === true || Boolean(d?.evidence));
    const info = el("need-description"),
      actions = el("need-actions");
    info.replaceChildren();
    actions.replaceChildren();
    if (!d) {
      clearBody();
      closeReply();
      return;
    }
    if (d.text) info.append(node("p", "", d.text));
    if (d.row.human_decision) info.append(reviewFacts(d.row, d.evidence));
    renderEvidence(info, d.evidence, d.evidenceError);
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
      const uncertain = pendingReplies.get(selected)?.uncertain;
      if (d.reply || uncertain) {
        const label = uncertain ? "Review unknown instruction receipt"
          : d.row.human_decision && d.row.agent ? "Reply to " + d.row.agent : "Reply";
        const reply = button(label, openReply);
        reply.id = "reply-request";
        actions.append(reply);
        const reason = replyRefusal(d);
        if (reason && !uncertain) actions.append(node("span", "", reason));
      }
      const read = button("Read source request", openMessage);
      read.id = "read-message";
      actions.append(read);
      const ack = button("Acknowledge delivery", acknowledge);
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
    if (d.row.human_decision) renderDeferral(d.row, actions);
    if (!d.row.human_decision && d.row.alert_id && list &&
        [...rows(list.current), ...rows(list.standing)].some(r => r.alert_id === d.row.alert_id)) {
      const hide = !hidden.has(d.row.alert_id);
      const toggle = button(hide ? "Hide on this browser" : "Restore alert", () => toggleAlert(d.row, hide));
      toggle.id = "toggle-alert";
      actions.append(toggle);
    }
    if (!preserveBody) clearBody();
    const ref = new URLSearchParams(location.search).get("source");
    if (ref && el("desk-source-reader").hidden) {
      const member = ref === "request" ? null : sourceByEvent(ref);
      if (member || ref === "request") readSource(member);
    }
    if (focus) el(focus)?.focus({ preventScroll: true });
  }
  async function loadDetail(open = false, force = false) {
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
      const candidate = rows(list?.current).find(row => row.key === key);
      if (candidate && !candidate.human_decision && !candidate.owner_decision) el("desk-maintenance").open = true;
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
    const signal = detailController.signal;
    try {
      const [res, evidence] = await Promise.all([
        fetch("/api/swarm/needs/detail?" + new URLSearchParams({ key }), { signal }),
        key.startsWith("sent:") ? readIssue(key, signal)
          .then(value => ({ value })).catch(error => ({ error })) : null,
      ]);
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (!res.ok && res.status !== 404) throw Error();
      const d = res.ok ? await res.json() : evidence?.value ? {
        row: { key, title: "Issue follow-through", kind: "Issue" },
      } : null;
      if (version === selectionVersion && selected === key) {
        if (d) {
          d.evidence = evidence?.value;
          d.evidenceError = evidence?.error?.message;
          detailCache.set(key, d);
        } else {
          detailCache.delete(key);
        }
        updateDetail(d, !changed, changed || force);
      }
    } catch (e) {
      if (e.name !== "AbortError" && version === selectionVersion) {
        noticeKey = undefined;
        invalidatePreview();
        set(el("detail-notice"), "Detail could not be read.");
        if (!detail) set(el("detail-title"), "Issue unavailable");
      }
    }
  }
  function sourceByEvent(id) {
    const issue = detail?.evidence;
    return [issue?.request, issue?.instruction, ...rows(issue?.members)].find(member => member?.event_id === id);
  }
  function openMessage(event, member) {
    const params = new URLSearchParams(location.search);
    params.set("source", member?.event_id || "request");
    history.pushState({ deskSource: true }, "", "/needs?" + params + location.hash);
    readSource(member, event.currentTarget);
  }
  async function readSource(member, opener) {
    const key = selected;
    clearBody();
    sourceOpener = opener;
    const heading = el("desk-source-heading");
    const reader = el("desk-source-reader");
    const body = el("message-body");
    const params = new URLSearchParams({ key });
    const path = member ? "/api/swarm/issue-evidence/source" : "/api/swarm/needs/message";
    if (member) params.set("event", member.event_id);
    set(heading, member?.record?.record_id
      ? "Source " + member.record.record_id + " v" + member.record.version : "Source request");
    reader.hidden = false;
    panel.classList.add("desk-reading-source");
    set(body, "Reading source…");
    heading.focus();
    bodyController = new AbortController();
    const version = bodyVersion;
    try {
      const res = await fetch(path + "?" + params, { signal: bodyController.signal });
      if (version !== bodyVersion || key !== selected) return;
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (!res.ok) {
        set(body, [403, 404].includes(res.status) ? "Source unavailable in this scope." : "Source could not be read.");
        return;
      }
      const data = await res.json();
      if (version !== bodyVersion || key !== selected) return;
      set(body, data.withheld ? "Source text withheld." : (data.body || "") + (data.truncated ? "\nMessage cut at 16 KiB." : ""));
    } catch {
      if (version === bodyVersion) set(body, "Source could not be read.");
    }
  }
  function returnFromSource() {
    const target = sourceOpener?.isConnected ? sourceOpener : el("detail-title");
    clearBody();
    target.focus();
  }
  function closeSource() {
    if (history.state?.deskSource) history.back();
    else {
      history.replaceState(null, "", detailURL(chosen()));
      returnFromSource();
    }
  }
  el("desk-close-source").onclick = closeSource;
  function replyRefusal(d) {
    if (d?.reply?.reason) return d.reply.reason;
    if (recordedReplies.has(d?.row.key)) return "Already replied. The delivery stays in the inbox until you acknowledge it.";
    if (d?.evidenceError) return d.evidenceError;
    if (d?.evidence && (d.evidence.coverage === "partial" || !d.evidence.revision))
      return "The issue evidence is incomplete. A scoped instruction needs the exact source revision.";
    return "";
  }
  function ready() {
    for (const control of el("need-description").querySelectorAll("button[data-cancel]"))
      control.disabled = control.dataset.held === "true" || !state().ready;
    const reply = el("reply-request");
    const uncertain = pendingReplies.get(selected)?.uncertain;
    if (reply) reply.disabled = (!uncertain && !!replyRefusal(pendingDetail || detail)) || !state().ready;
    const send = el("desk-confirm-reply");
    if (send) send.disabled = !state().ready || (previewsInvalid && !uncertain) ||
      send.dataset.sending === "true";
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
        await loadDetail(false, true);
        if (key === selected) notify("Delivery acknowledged.");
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
  let replyKey, noticeKey;
  const pendingReplies = new Map();
  const recordedReplies = new Set();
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
  function invalidatePreview() {
    if (!el("desk-confirm-reply")) return;
    previewsInvalid = true;
    const status = el("desk-reply-status");
    if (status && !pendingReplies.get(selected)?.uncertain)
      set(status, "This preview needs a fresh review. Your draft is saved while this issue stays open.");
    ready();
  }
  function closeReply() {
    el("need-reply")?.remove();
    el("need-cancel")?.remove();
    replyKey = undefined;
    previewsInvalid = false;
    panel.classList.remove("desk-reviewing");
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
  // A one-line decision reason: no control characters (C0, DEL, C1) and no
  // Unicode line or paragraph separator. The store applies the same rule.
  const lineBreak = /[\u0000-\u001f\u007f-\u009f\u2028\u2029]/;
  function openReply() {
    closeReply();
    clearNotice();
    replyKey = selected;
    const form = node("form", "need-reply desk-reply");
    form.id = "need-reply";
    function field(label, tag) {
      const wrap = node("label", "", label);
      const input = node(tag);
      input.required = true;
      wrap.append(input);
      form.append(wrap);
      return input;
    }
    const recipient = detail.row.agent || "the original sender";
    form.append(node("h3", "", "Reply to " + recipient));
    // CAIRN-1098: a request may be answered with a scoped decision. The
    // offer is display metadata; the store validates the decision again.
    const offer = detail?.reply?.decision;
    let decide;
    if (offer) {
      const modes = node("fieldset", "desk-decision-mode");
      modes.append(node("legend", "", "Answer with"));
      decide = {};
      for (const [value, label] of [["words", "A message"], ["decision", "A decision"]]) {
        const wrap = node("label", "");
        const radio = node("input");
        radio.type = "radio";
        radio.name = "desk-answer-mode";
        radio.value = value;
        radio.checked = value === "words";
        radio.id = "desk-mode-" + value;
        radio.onchange = () => showMode();
        wrap.append(radio, document.createTextNode(" " + label));
        modes.append(wrap);
      }
      form.append(modes);
    }
    const summary = field("Summary", "input");
    summary.maxLength = 280;
    const body = field("Message", "textarea");
    if (offer) {
      const choices = node("fieldset", "desk-decision");
      choices.id = "desk-decision";
      choices.append(node("legend", "", "Decision"));
      decide.radios = offer.choices.map(choice => {
        const wrap = node("label", "");
        const radio = node("input");
        radio.type = "radio";
        radio.name = "desk-decision-choice";
        radio.value = choice;
        radio.id = "desk-choice-" + choice;
        wrap.append(radio, document.createTextNode(" " + choice));
        choices.append(wrap);
        return radio;
      });
      const reasonWrap = node("label", "", "Reason (one line; required to revise)");
      decide.reason = node("input");
      decide.reason.id = "desk-decision-reason";
      // No maxLength: it counts UTF-16 units and would cut text silently.
      // The store counts code points; the page counts them the same way
      // and says so as the operator types, without shortening anything.
      const count = node("p", "desk-meta");
      count.id = "desk-decision-reason-count";
      count.setAttribute("aria-live", "polite");
      const showCount = () => {
        const used = [...decide.reason.value].length;
        const over = used - offer.reason_limit;
        count.textContent = over > 0
          ? used + " of " + offer.reason_limit + " characters: shorten by " + over + " before review."
          : used + " of " + offer.reason_limit + " characters.";
        count.classList.toggle("desk-over-limit", over > 0);
        decide.reason.setAttribute("aria-invalid", String(over > 0 || lineBreak.test(decide.reason.value)));
      };
      decide.reason.addEventListener("input", showCount);
      decide.reason.setAttribute("aria-describedby", count.id);
      reasonWrap.append(decide.reason);
      decide.showCount = showCount;
      showCount();
      choices.append(reasonWrap, count, node("p", "desk-meta",
        "A decision is recorded as evidence for the requester. It starts no action and grants no authority."));
      decide.fieldset = choices;
      form.append(choices);
    }
    function decisionMode() {
      return Boolean(decide) && el("desk-mode-decision")?.checked;
    }
    function showMode() {
      const deciding = decisionMode();
      summary.parentElement.hidden = body.parentElement.hidden = deciding;
      summary.required = body.required = !deciding;
      if (decide) decide.fieldset.hidden = !deciding;
    }
    showMode();
    const review = node("button", "", "Review instruction");
    review.type = "submit";
    const cancel = button("Close draft", () => {
      closeReply();
      el("reply-request")?.focus({ preventScroll: true });
    });
    const status = node("p", "desk-meta");
    status.id = "desk-reply-status";
    status.setAttribute("role", "status");
    const previewPanel = node("section", "desk-reply-preview");
    previewPanel.hidden = true;
    form.append(review, cancel, status, previewPanel);
    const edit = () => {
      previewPanel.hidden = true;
      panel.classList.remove("desk-reviewing");
      previewPanel.replaceChildren();
      previewsInvalid = false;
      review.hidden = false;
      cancel.hidden = false;
      summary.readOnly = body.readOnly = false;
      if (decide) {
        decide.reason.readOnly = false;
        for (const radio of [...decide.radios, ...form.querySelectorAll("[name=desk-answer-mode]")]) radio.disabled = false;
      }
      (decisionMode() ? decide.radios[0] : summary).focus();
    };
    function showPreview(intent) {
      previewsInvalid = false;
      set(status, intent.uncertain ? "Receipt unknown. Check again using the same instruction." : "");
      const send = button(intent.uncertain ? "Check instruction receipt"
        : (intent.decision ? "Send decision to " : "Send instruction to ") + intent.recipient,
        () => sendReply(form, intent, status, send, back));
      send.id = "desk-confirm-reply";
      const back = button("Edit draft", edit);
      back.disabled = Boolean(intent.uncertain);
      const heading = node("h4", "", intent.decision ? "Review decision" : "Review instruction");
      heading.tabIndex = -1;
      const words = node("pre", "desk-reply-text", intent.body);
      const issue = intent.evidence;
      if (intent.decision) {
        previewPanel.replaceChildren(heading, facts([
          ["Recipient", intent.recipient],
          ["In reply to", title(intent.row)],
          ["Decision", intent.decision.choice],
          ["Reason", intent.decision.reason],
          ["Request revision", String(intent.decision.revision)],
          ["Effect", "Records your decision as evidence for the requester. It starts no action and grants no authority."],
        ]), node("p", "desk-meta", "The store checks the choice, the request and its revision again when you send."), send, back);
      } else previewPanel.replaceChildren(heading, facts([
        ["Recipient", intent.recipient],
        ["In reply to", title(intent.row)],
        ["Objective", issue?.objective || objectiveName(intent.row)],
        ["Artifact", issue?.artifact],
        ["Artifact revision", issue?.artifact_revision],
        ["Operation", issue?.operation],
        ["Effect", intent.row.consequence || "Send a scoped reply to the original request."],
        ["Expected evidence", issue && issueConditions(issue).join(" · ")],
        ["Verifier", issue?.verifier],
        ["Decision cutoff", cutoff(intent.row.due_at)],
        ["Summary", intent.summary],
      ]), words, node("p", "desk-meta", issue
        ? "Sending binds your reply to the operation and evidence requirements shown above."
        : "Sending records the instruction. Delivery, execution and checks have separate states."), send, back);
      previewPanel.hidden = false;
      panel.classList.add("desk-reviewing");
      review.hidden = true;
      cancel.hidden = true;
      summary.readOnly = body.readOnly = true;
      if (decide) {
        decide.reason.readOnly = true;
        for (const radio of [...decide.radios, ...form.querySelectorAll("[name=desk-answer-mode]")]) radio.disabled = true;
      }
      heading.focus();
      ready();
    }
    form.onsubmit = async (event) => {
      event.preventDefault();
      if (review.hidden || selected !== replyKey) return;
      let decision;
      if (decisionMode()) {
        const choice = decide.radios.find(radio => radio.checked)?.value;
        const reason = decide.reason.value;
        if (!choice) {
          set(status, "Choose " + offer.choices.join(", ") + ".");
          return;
        }
        if (reason !== reason.trim() || lineBreak.test(reason)) {
          set(status, "Write the reason as one line without leading or trailing spaces.");
          return;
        }
        if ([...reason].length > offer.reason_limit) {
          set(status, "Shorten the reason to " + offer.reason_limit + " characters.");
          return;
        }
        if (choice === "revise" && !reason) {
          set(status, "Give a reason to ask for a revision.");
          return;
        }
        decision = { choice, request_event_id: offer.request_event_id, revision: offer.revision };
        if (reason) decision.reason = reason;
      } else if (!summary.value.trim() || !body.value.trim()) {
        set(status, "Enter a summary and a message.");
        return;
      }
      if (!decision && new TextEncoder().encode(summary.value).length > 280) {
        set(status, "Shorten the summary to 280 UTF-8 bytes.");
        return;
      }
      const key = selected;
      if (!state().ready) {
        set(status, "Waiting for a fresh store read.");
        return;
      }
      review.disabled = true;
      try {
        await loadDetail(false, true);
        if (!form.isConnected || selected !== key) return;
        const refusal = replyRefusal(detail);
        if (!detail?.reply || refusal || !state().ready) {
          set(status, refusal || "This reply is unavailable in the current read.");
          return;
        }
        if (decision) {
          const current = detail.reply.decision;
          if (!current || current.request_event_id !== decision.request_event_id || current.revision !== decision.revision) {
            set(status, "The request changed. Read it again before deciding.");
            return;
          }
          showPreview({
            key, decision, summary: "Decision: " + decision.choice, draft: "",
            body: "Decision: " + decision.choice + (decision.reason ? "\nReason: " + decision.reason : ""),
            premise: premise(detail), recipient: detail.row.agent || "the original sender", row: detail.row,
            id: crypto.randomUUID(),
          });
          return;
        }
        const evidence = detail.evidence;
        const intent = {
          key, summary: summary.value, draft: body.value,
          body: evidence ? body.value + "\n\n" + issueDirection(evidence) : body.value,
          premise: premise(detail),
          recipient: detail.row.agent || "the original sender", row: detail.row, evidence,
          issue: evidence && { issue_id: evidence.issue_id, revision: evidence.revision },
          id: crypto.randomUUID(),
        };
        showPreview(intent);
      } finally {
        review.disabled = false;
      }
    };
    el("need-actions").after(form);
    const pending = pendingReplies.get(selected);
    if (pending?.uncertain) {
      if (pending.decision && decide) {
        el("desk-mode-decision").checked = true;
        showMode();
        for (const radio of decide.radios) radio.checked = radio.value === pending.decision.choice;
        decide.reason.value = pending.decision.reason || "";
        decide.showCount();
      } else {
        summary.value = pending.summary;
        body.value = pending.draft;
      }
      showPreview(pending);
    } else summary.focus();
  }
  async function sendReply(form, intent, status, send, back) {
    const key = intent.key;
    const retryState = intent;
    let scope = state();
    if (key !== selected || !scope.ready || (previewsInvalid && !retryState.uncertain)) return;
    send.dataset.sending = "true";
    set(status, retryState.uncertain ? "Checking instruction receipt…" : "Rechecking preview…");
    ready();
    try {
      if (!retryState.uncertain) {
        await loadDetail();
        scope = state();
        if (key !== selected || !form.isConnected) return;
        if (!scope.ready || previewsInvalid || !detail?.reply || replyRefusal(detail) ||
            intent.premise !== premise(detail)) {
          invalidatePreview();
          return;
        }
      }
      const session = await fetch("/api/auth/session");
      const auth = await session.json();
      if (!auth.authenticated) {
        clearBody();
        location.reload();
        return;
      }
      const current = state();
      if (key !== selected || !form.isConnected) return;
      if (!current.ready || current.window !== scope.window || current.stream !== scope.stream ||
          (previewsInvalid && !retryState.uncertain)) {
        invalidatePreview();
        return;
      }
      retryState.uncertain = true;
      pendingReplies.set(key, retryState);
      back.disabled = true;
      set(status, "Sending instruction…");
      const res = await fetch("/api/swarm/needs/reply", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": auth.csrf_token,
        },
        body: JSON.stringify(intent.decision
          ? { key, request_id: retryState.id, stream: current.stream, window: current.window, decision: intent.decision }
          : {
            key, request_id: retryState.id, stream: current.stream, window: current.window,
            summary: intent.summary, body: intent.body, issue: intent.issue,
          }),
      });
      if (res.status === 401) {
        clearBody();
        location.reload();
        return;
      }
      if (key !== selected || !form.isConnected) return;
      if (res.ok) {
        pendingReplies.delete(key);
        recordedReplies.add(key);
        closeReply();
        detailCache.delete(key);
        if (detail) writeDetail(detail, false);
        evidenceIndex = undefined;
        evidenceCheckAt = 0;
        await loadDetail(false, true);
        if (key !== selected) return;
        refreshEvidenceIndex();
        notify(intent.decision
          ? "Decision recorded as evidence. It starts no action. The delivery stays in your inbox until you acknowledge it."
          : "Instruction recorded. The delivery stays in your inbox until you acknowledge it.");
        el("detail-title").focus({ preventScroll: true });
        return;
      }
      if (res.status >= 500) throw Error();
      const refusal = await res.json().catch(() => ({}));
      retryState.uncertain = false;
      pendingReplies.delete(key);
      back.disabled = false;
      if (res.status === 409) {
        invalidatePreview();
        await loadDetail();
      }
      set(status, refusal.error || "Reply refused. Review the current request.");
    } catch {
      if (key === selected && form.isConnected) {
        set(status, retryState.uncertain
          ? "Receipt unknown. Check again using the same instruction."
          : "Could not reach the decision desk. Review again when it reconnects.");
        if (retryState.uncertain) set(send, "Check instruction receipt");
      }
    } finally {
      send.dataset.sending = "false";
      ready();
    }
  }
  function dismiss() {
    history.replaceState(null, "", detailURL());
    closeDetail();
  }
  el("close-detail").onclick = dismiss;
  dialog.addEventListener("keydown", (event) => {
    if (event.key !== "Tab") return;
    const controls = [...dialog.querySelectorAll(
      "button:enabled, a[href], input:enabled, select:enabled, textarea:enabled, summary, [tabindex='0']",
    )].filter(control => control.getClientRects().length);
    const active = document.activeElement;
    const first = controls[0];
    const last = controls.at(-1);
    if ((event.shiftKey && active === first) || (!event.shiftKey && active === last)) {
      event.preventDefault();
      (event.shiftKey ? last : first)?.focus();
    }
  });
  dialog.addEventListener("cancel", (e) => {
    e.preventDefault();
    if (!el("desk-source-reader").hidden) closeSource();
    else dismiss();
  });
  window.addEventListener("popstate", () => {
    if (!full || !list) return;
    if (selected && chosen() === selected) {
      const ref = new URLSearchParams(location.search).get("source");
      if (ref) {
        const member = ref === "request" ? null : sourceByEvent(ref);
        if (member || ref === "request") readSource(member);
      } else if (!el("desk-source-reader").hidden) returnFromSource();
    }
    renderList(list);
  });
  panel.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !dialog.open && !el("desk-source-reader").hidden) {
      event.preventDefault();
      closeSource();
    }
  });
  window.addEventListener("hashchange", openSection);
  window.addEventListener("pagehide", () => closeDetail(false));
  mobile.addEventListener("change", () => {
    placeDetail();
    if (preview) renderPlant(preview);
  });
  return { full, renderPlant, renderList, ready, clearBody, showInitial, updateConnection };
}
