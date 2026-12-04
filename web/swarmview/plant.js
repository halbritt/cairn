"use strict";
(() => {
  const el = (id) => document.getElementById(id);
  const words = ["needs you", "stalled", "working", "finished", "idle"];
  const kind = (state) => (state === "needs you" ? "needs" : state);
  const countState = (state, count) => state === "needs you"
    ? count + (count === 1 ? " agent awaiting input" : " agents awaiting input")
    : count + " " + state;
  const time = (ms) =>
    Number.isFinite(ms)
      ? new Date(ms).toLocaleTimeString([], {
          hour: "2-digit",
          minute: "2-digit",
        })
      : "time unknown";
  // Source timestamps use the server clock. Between ticks only elapsed
  // monotonic time on the device contributes to their age.
  let serverAtTick = NaN,
    receivedAtTick = NaN;
  const elapsed = (stamp) =>
    serverAtTick - stamp + (performance.now() - receivedAtTick);
  const age = (ms) => {
    if (!Number.isFinite(elapsed(ms))) return "age unknown";
    const s = Math.max(0, Math.floor(elapsed(ms) / 1000));
    return s < 60
      ? s + " s"
      : s < 3600
        ? Math.floor(s / 60) + " min"
        : s < 172800
          ? Math.floor(s / 3600) + " h"
          : Math.floor(s / 86400) + " d";
  };
  // The time until a provider's moment, by the server clock.
  const until = (ms) => {
    const s = Math.floor(-elapsed(ms) / 1000);
    if (!Number.isFinite(s)) return "at a time not known";
    if (s <= 0) return "now";
    const d = Math.floor(s / 86400),
      h = Math.floor((s % 86400) / 3600),
      m = Math.floor((s % 3600) / 60);
    return (
      "in " +
      (d
        ? d + " d " + h + " h"
        : h
          ? h + " h " + m + " min"
          : m
            ? m + " min"
            : s + " s")
    );
  };
  const set = (node, value) => {
    if (node.textContent !== value) node.textContent = value;
  };
  function node(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }
  let census,
    db = NaN,
    panes = NaN,
    paneState = "waiting",
    good,
    store = "waiting",
    connected = false,
    partial = false,
    omitted = 0;
  let began = Infinity,
    streamKey = "",
    cursor = "",
    delay = 1000,
    epoch = 0;
  let authenticated = false, source, streamLimited = false, transportFailed = false;
  const decisionDesk = location.pathname === "/" || location.pathname === "/needs";
  if (decisionDesk) document.body.classList.add("decision-desk-page");
  function recentStoreRead() {
    const age = elapsed(db);
    return connected && store === "live" && age >= 0 && age <= 10000;
  }
  function freshStore() {
    return recentStoreRead() && db >= began;
  }
  const attention = factoryAttention({
    el,
    node,
    set,
    age,
    time,
    state: () => ({
      stream: streamKey,
      window: cursor.split("/")[0],
      ready: freshStore() && !partial,
    }),
  });
  if (attention.full) {
    document.body.classList.add("needs-page");
    set(document.querySelector("h1"), "Needs you");
    document.title = "Needs you · Cairn";
    for (const a of document.querySelectorAll("nav [aria-current]"))
      a.removeAttribute("aria-current");
    for (const a of document.querySelectorAll("[data-needs-nav]"))
      a.setAttribute("aria-current", "page");
  }
  const shift = factoryShiftPage({ el, node, set });
  const directoryPage = location.pathname === "/agents";
  const directory = directoryPage && factoryDirectory({ el, node, set, age });
  factoryAgentLinks(el("view"));
  const capacityPage = location.pathname === "/capacity";
  const capacity = factoryCapacityPage({ el, node, set, age, time, until });
  if (capacityPage) {
    document.body.classList.add("capacity-page");
    set(document.querySelector("h1"), "Capacity");
    document.title = "Capacity · Cairn";
    document
      .querySelector("header nav [aria-current]")
      .removeAttribute("aria-current");
    for (const a of document.querySelectorAll('nav [href="/capacity"]'))
      a.setAttribute("aria-current", "page");
  }
  el("window-source").hidden = el("window-age").hidden =
    attention.full || shift.full;
  el("pane-source").hidden = el("pane-age").hidden = shift.full;
  // Shift activity has no host reader, so it lists none of them.
  for (const id of ["quota-source", "quota-age", "token-source", "token-age"])
    el(id).hidden = shift.full;
  let windows = {},
    quota,
    tokens;
  let lineID = "";
  if (location.pathname.startsWith("/line/")) {
    try {
      lineID = decodeURIComponent(location.pathname.slice(6)) || "unknown";
    } catch {
      lineID = "unknown";
    }
    document.body.classList.add("line-page");
    document.querySelector("h1").id = "line-name";
    set(el("line-name"), "Line");
    document.title = "Line · Cairn";
    document.querySelector("header nav a").removeAttribute("aria-current");
  }
  const stationID = location.pathname.startsWith("/agent/")
    ? location.pathname.slice(7)
    : "";
  const detail =
    (stationID || lineID) &&
    factoryDetailPage(stationID ? "station" : "line", stationID || lineID, {
      el,
      node,
      set,
      age,
      state: () => ({
        stream: streamKey,
        cursor,
        ready: freshStore() && !partial,
      }),
    });
  const fresh = el("fresh"),
    sources = el("sources");
  const lineName = (line) => (line.withheld ? "text withheld" : line.name);
  function freshness() {
    const live = freshStore();
    if (
      shift.full ||
      (!lineID && !stationID && !capacityPage && !attention.full)
    )
      shift.period(db);
    const waiting = Number.isFinite(began) && db < began && recentStoreRead();
    const stale = Boolean(census && !live && !waiting);
    const paneOld =
      paneState !== "waiting" &&
      (paneState !== "live" ||
        !(elapsed(panes) >= 0 && elapsed(panes) <= 30000));
    const short = innerWidth <= 320;
    const problems = [];
    if (stale || store === "not readable") problems.push("store");
    if (!shift.full && paneOld) problems.push("panes");
    const windowFailed =
      !attention.full && ["old", "not readable"].includes(windows.status);
    if (!shift.full && windowFailed) problems.push("windows");
    const windowDetail = windows.failed
      ? " · failed since " + time(Date.parse(windows.failed))
      : "";
    set(
      el("window-age"),
      (windows.status || "waiting") +
        windowDetail +
        (windows.good
          ? " · last good " + age(Date.parse(windows.good)) + " ago"
          : ""),
    );
    // Quota and tokens fail apart from the store and from each other. A
    // server with no target for them names that in the list, not as a fault.
    for (const [id, name, src] of [
      ["quota-age", "quota", quota],
      ["token-age", "tokens", tokens],
    ]) {
      if (
        !attention.full &&
        !shift.full &&
        src &&
        ["old", "not readable"].includes(src.status)
      )
        problems.push(name);
      set(
        el(id),
        capacity.sourceState(src) +
          (src?.read
            ? (src.status === "live" ? " · last read " : " · last good ") +
              time(Date.parse(src.read))
            : ""),
      );
    }
    if (capacityPage && census) capacity.source(windows, time);
    if (capacityPage && quota) capacity.readers(quota);
    const label = live
      ? problems.length
        ? "Sources · " + problems.length + " unavailable"
        : partial
          ? "Partial updates"
          : short
            ? "Live"
            : "Live, read " + age(db) + " ago"
      : stale
        ? "Not live " + time(db)
        : "Waiting for the first read";
    set(fresh, label);
    if (decisionDesk && authenticated) {
      const phase = !connected && transportFailed ? "disconnected"
        : store !== "waiting" && store !== "live" ? "failed"
        : live ? (partial ? "partial" : "live") : "reading";
      attention.updateConnection({ phase, observedAt: Number.isFinite(db) ? db : undefined });
    }
    attention.ready();
    if (detail) detail.ready();
    const view = el("view");
    view.dataset.stale = String(stale);
    if (live || waiting) {
      for (const value of view.querySelectorAll(
        "time[datetime]:not(.shift-clock):not(.until):not(.desk-clock)",
      ))
        set(value, age(Date.parse(value.dateTime)));
    }
    for (const value of view.querySelectorAll("time.context-age"))
      set(value, age(Date.parse(value.dateTime)));
    for (const value of view.querySelectorAll("time.until"))
      set(value, until(Date.parse(value.dateTime)));
    const stamp = stale && Number.isFinite(db) ? "last good " + time(db) : "";
    for (const n of view.querySelectorAll(".last-good")) set(n, stamp);
    set(
      el("store-age"),
      (live ? "live" : waiting ? "waiting" : store === "live" ? "old" : store) +
        (Number.isFinite(db) ? " · last read " + time(db) : ""),
    );
    set(
      el("pane-age"),
      (paneOld && paneState === "live" ? "old" : paneState) +
        (Number.isFinite(panes) ? " · last read " + time(panes) : ""),
    );
    set(
      el("status"),
      streamLimited
        ? census
          ? "Five other Swarm views are live. Showing a snapshot while waiting for a connection."
          : "Five other Swarm views are live. Waiting for a snapshot."
        : problems.length
        ? "Not readable: " +
            problems.join(", ") +
            (stale ? " · as of " + time(db) : "")
        : partial
          ? "Partial: updates are held back · " + omitted + " events not sent"
          : "",
    );
    document.documentElement.dataset.storeReady = String(
      Boolean(live && census && !partial && !census.invalid),
    );
  }
  function toggle(open) {
    sources.hidden = !open;
    fresh.setAttribute("aria-expanded", String(open));
  }
  el("sign-out").onclick = async () => {
    attention.clearBody();
    if (detail) detail.clear();
    const r = await fetch("/api/auth/session"),
      auth = await r.json();
    if (auth.authenticated)
      await fetch("/api/auth/logout", {
        method: "POST",
        headers: { "X-CSRF-Token": auth.csrf_token },
      });
    location.reload();
  };
  fresh.onclick = () => toggle(sources.hidden);
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !sources.hidden) {
      toggle(false);
      fresh.focus();
    }
  });
  function mark(state) {
    return node("i", "mark " + kind(state));
  }
  function row(l, compact) {
    const li = node("li", "line");
    li.dataset.line = l.id;
    const a = node("a", "", lineName(l));
    a.href = "/line/" + encodeURIComponent(l.id);
    li.append(a);
    const picture = node("span", "marks");
    picture.setAttribute("aria-hidden", "true");
    const limit = compact ? 30 : l.agents.length;
    for (const agent of l.agents.slice(0, limit))
      picture.append(mark(agent.state));
    if (l.agents.length > limit)
      picture.append(
        node("span", "more", "+" + (l.agents.length - limit) + " more"),
      );
    li.append(picture);
    const counts = new Map();
    for (const a of l.agents)
      counts.set(a.state, (counts.get(a.state) || 0) + 1);
    const parts = [...counts].map(([state, n]) => countState(state, n));
    const summary = node(
      "span",
      "counts",
      l.agents.length
        ? l.agents.length +
            " " +
            (l.agents.length === 1 ? "agent" : "agents") +
            ": " +
            parts.join(", ")
        : "No agent online",
    );
    if (l.kind === "campaign" && (l.headline || l.active_assignments || l.completed_assignments)) {
      const count = l.active_assignments || 0;
      const progress = node("small", "line-progress",
        count + " active assignment" + (count === 1 ? "" : "s") + " · " + (l.completed_assignments || 0) + " completed");
      summary.append(progress);
      if (l.headline) {
        const headline = node("span", "brief-headline", l.headline);
        if (l.brief_as_of) {
          const stamp = node("time", "", age(Date.parse(l.brief_as_of)));
          stamp.dateTime = l.brief_as_of;
          headline.append(" · ", stamp, " ago");
        }
        summary.append(headline);
      }
    }
    if (l.offline)
      summary.append(node("span", "offline", " · +" + l.offline + " offline"));
    if (l.context) {
      const peak = node("small", "line-context");
      capacity.measure(peak, l.context, census.capacity?.last_good);
      summary.append(peak);
    }
    summary.append(node("small", "last-good"));
    li.append(summary);
    if (!compact) {
      const queue = node(
        "span",
        "queue",
        l.queue ? l.queue + " in queue · oldest " : "Queue empty",
      );
      if (l.queue && l.oldest) {
        const value = node("time", "", age(Date.parse(l.oldest)));
        value.dateTime = l.oldest;
        queue.append(value);
      }
      li.append(queue);
    }
    return li;
  }
  const rowVersions = new WeakMap();
  function updateRows(id, lines, compact) {
    const list = el(id);
    const existing = new Map(
      [...list.children].map((n) => [n.dataset.line, n]),
    );
    lines.forEach((l, i) => {
      const serialized = JSON.stringify(l);
      let item = existing.get(l.id);
      existing.delete(l.id);
      if (!item || rowVersions.get(item) !== serialized) {
        const next = row(l, compact);
        rowVersions.set(next, serialized);
        if (item) {
          const target = document.activeElement === item.querySelector("a");
          item.replaceWith(next);
          if (target) next.querySelector("a").focus({ preventScroll: true });
        }
        item = next;
      }
      if (item !== list.children[i])
        list.insertBefore(item, list.children[i] || null);
    });
    for (const n of existing.values()) n.remove();
  }
  function render(c) {
    const focusID =
      document.activeElement?.closest("[data-line]")?.dataset.line;
    const previousY = window.scrollY;
    census = c;
    if (decisionDesk) document.body.dataset.deskSnapshot = "true";
    if (directoryPage) {
      el("view").hidden = false;
      directory(c);
      freshness();
      return;
    }
    if (shift.full) {
      shift.render(c);
      freshness();
      return;
    }
    if (capacityPage) {
      el("view").hidden = el("capacity-screen").hidden = false;
      capacity.render(c);
      freshness();
      return;
    }
    if (detail) {
      el("view").hidden = false;
      detail.render(c);
      freshness();
      return;
    }
    if (attention.full) {
      attention.renderList(c);
      freshness();
      return;
    }
    shift.render(c.shift);
    capacity.preview(c.capacity);
    capacity.plantQuota(c.quota);
    attention.renderPlant(c.needs);
    el("view").hidden = false;
    const fail = c.invalid;
    set(
      el("total"),
      fail
        ? "Census not valid: the parts do not add up · " +
            fail +
            (good
              ? " · last good count: " + good.n + " agents at " + time(good.at)
              : "")
        : c.total === 0
          ? "No agent is online"
          : c.total + " agents online in " + c.lines.length + " lines",
    );
    el("bar").replaceChildren();
    el("bar").hidden = Boolean(fail);
    el("legend").replaceChildren();
    const bands = c.panes === "live" ? words : ["stalled", "busy", "idle"];
    for (const w of fail || !c.total ? [] : bands) {
      const n = c.states[w] || 0;
      if (n) {
        const seg = node("span", "band " + kind(w));
        seg.style.flexGrow = n;
        el("bar").append(seg);
      }
      const key = node("span", "legend-item");
      key.append(mark(w), node("span", "", countState(w, n)));
      el("legend").append(key);
    }
    set(
      el("helper"),
      [
        c.helpers
          ? c.helpers +
            " helper conversation" +
            (c.helpers === 1 ? " is" : "s are") +
            " counted as agents."
          : "",
        c.helpers_unknown ? "Some Antigravity helper counts are unknown." : "",
      ]
        .filter(Boolean)
        .join(" "),
    );
    set(
      el("pane-note"),
      c.panes === "live"
        ? "Finished means the agent ended its turn."
        : "Pane state unavailable. Busy and idle come from the session. Agents awaiting input or finished cannot be distinguished.",
    );
    const idle = c.lines.filter((l) => l.idle);
    const compact = idle.length >= 3;
    updateRows(
      "lines",
      compact ? c.lines.filter((l) => !l.idle) : c.lines,
      false,
    );
    el("idle-block").hidden = !compact;
    updateRows("idle", compact ? idle : [], true);

    if (
      focusID &&
      document.activeElement?.closest("[data-line]")?.dataset.line !== focusID
    ) {
      const current = [...document.querySelectorAll("[data-line]")].find(
        (n) => n.dataset.line === focusID,
      );
      current?.querySelector("a")?.focus({ preventScroll: true });
    }
    if (window.scrollY !== previousY) window.scrollTo(0, previousY);
    freshness();
  }
  function connect() {
    if (!authenticated || document.hidden) return;
    source?.close();
    const own = ++epoch;
    if (decisionDesk) attention.showInitial();
    windows = {};
    quota = tokens = undefined;
    connected = false;
    began = Infinity;
    store = "waiting";
    let receivedCensus = false;
    let initialSnapshot;
    const address = new URL(
      directoryPage
        ? "/api/swarm/agents/stream"
        : stationID
          ? "/api/swarm/station/stream"
          : lineID
            ? "/api/swarm/line/stream"
            : attention.full
              ? "/api/swarm/needs/stream"
              : capacityPage
                ? "/api/swarm/capacity/stream"
                : shift.full
                  ? "/api/swarm/shift/stream"
                  : "/api/swarm/stream",
      location.origin,
    );
    address.searchParams.set("windows", "changes");
    if (shift.full) {
      address.searchParams.set("hours", shift.hours);
      if (shift.kind) address.searchParams.set("type", shift.kind);
    }
    if (stationID || lineID)
      address.searchParams.set("id", stationID || lineID);
    if (cursor) address.searchParams.set("cursor", cursor);
    source = new EventSource(address);
    function on(type, fn) {
      source.addEventListener(type, (e) => {
        if (own === epoch) fn(JSON.parse(e.data), e);
      });
    }
    on("stream-limit", async () => {
      source.close();
      streamLimited = true;
      freshness();
      const snapshot = new URL(address);
      snapshot.pathname = snapshot.pathname === "/api/swarm/stream"
        ? "/api/swarm/plant" : snapshot.pathname.replace(/\/stream$/, "");
      const field = snapshot.pathname.split("/").pop();
      try {
        const response = await fetch(snapshot);
        if (own !== epoch) return;
        if (response.status === 401) {
          location.reload();
          return;
        }
        const data = await response.json();
        if (own !== epoch) return;
        const value = data[field === "plant" ? "census" : field];
        if (value && data.tick) {
          receivedAtTick = performance.now();
          serverAtTick = Date.parse(data.tick.server_time);
          db = Date.parse(data.tick.db_observed_at);
          windows = data.tick.windows || {};
          render(value);
        }
      } catch {
        // The next connection attempt refreshes the snapshot too.
      }
      if (own === epoch) setTimeout(() => { if (epoch === own) connect(); }, 5000);
    });
    on("hello", (msg) => {
      streamLimited = false;
      streamKey = msg.stream;
      began =
        msg.scope ===
        (directoryPage
          ? "agents"
          : stationID
            ? "station:" + stationID
            : lineID
              ? "line:" + lineID
              : attention.full
                ? "needs"
                : capacityPage
                  ? "capacity"
                  : shift.full
                    ? "shift:" + shift.hours + ":" + shift.kind
                    : "plant")
          ? Date.parse(msg.started)
          : Infinity;
    });
    on("alive", () => {
      fetch(
        "/api/swarm/plant/heartbeat?stream=" + encodeURIComponent(streamKey),
      ).catch(() => {});
    });
    on("snapshot", (c, e) => {
      if (
        detail &&
        cursor &&
        cursor.split("/")[0] !== e.lastEventId.split("/")[0]
      )
        detail.clear();
      receivedCensus = true;
      cursor = e.lastEventId;
      // The first tick supplies the server clock and the age of the cached read.
      if (!census) initialSnapshot = c;
      else render(c);
    });
    on("tick", (t) => {
      receivedAtTick = performance.now();
      serverAtTick = Date.parse(t.server_time);
      connected = receivedCensus;
      if (connected) transportFailed = false;
      store = t.store;
      if (t.store === "live" && !t.db_observed_at) store = "not readable";
      if (
        (t.store === "live" ||
          lineID ||
          stationID ||
          capacityPage ||
          shift.full) &&
        t.db_observed_at
      ) {
        db = Date.parse(t.db_observed_at);
        const observed = initialSnapshot ?? census;
        if (!observed?.invalid && Number.isInteger(observed?.total))
          good = { n: observed.total, at: db };
      }
      if (t.windows) windows = t.windows;
      if (t.quota) quota = t.quota;
      if (t.tokens) tokens = t.tokens;
      paneState = t.pane_status || "waiting";
      if (t.panes_observed_at) panes = Date.parse(t.panes_observed_at);
      partial = Boolean(t.partial);
      omitted = t.omitted || 0;
      if (store === "live") delay = 1000;
      if (initialSnapshot) {
        render(initialSnapshot);
        initialSnapshot = undefined;
      } else freshness();
    });
    on("reset", () => {
      source.close();
      attention.clearBody();
      if (detail) detail.clear();
      location.reload();
    });
    source.onerror = () => {
      if (own !== epoch) return;
      source.close();
      attention.clearBody();
      if (detail) detail.clearBody();
      connected = false;
      transportFailed = true;
      freshness();
      setTimeout(
        async () => {
          if (own !== epoch) return;
          try {
            const r = await fetch("/api/auth/session");
            if (r.ok && !(await r.json()).authenticated) {
              location.reload();
              return;
            }
          } catch {}
          if (own === epoch) connect();
        },
        delay * (1 + Math.random() / 5),
      );
      delay = Math.min(30000, delay * 2);
    };
  }
  for (const button of document.querySelectorAll(".desk-retry")) {
    button.onclick = () => {
      transportFailed = false;
      connect();
      freshness();
    };
  }
  function suspend() {
    ++epoch;
    source?.close();
    source = undefined;
    connected = false;
    streamLimited = false;
    attention.clearBody();
    if (detail) detail.clearBody();
    freshness();
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) suspend();
    else if (!source) connect();
  });
  window.addEventListener("pagehide", suspend);
  window.addEventListener("pageshow", () => { if (!source) connect(); });
  async function login(token) {
    const r = await fetch("/api/auth/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token }),
    });
    if (!r.ok) throw Error();
    el("login").hidden = true;
    authenticated = true;
    connect();
  }
  el("login").onsubmit = async (e) => {
    e.preventDefault();
    const input = e.target.elements.token;
    const token = input.value;
    input.value = "";
    try {
      await login(token);
    } catch {
      set(el("status"), "Sign-in failed.");
    }
  };
  async function start() {
    const token = new URLSearchParams(location.hash.slice(1)).get("token");
    if (
      location.hash &&
      !["#standing", "#desk-maintenance", "#desk-deferred", "#unanswered", "#census-heading", "#station-inbox", "#station-controls"].includes(
        location.hash,
      )
    )
      history.replaceState(null, "", location.pathname + location.search);
    try {
      if (token) {
        await login(token);
        return;
      }
      const r = await fetch("/api/auth/session");
      if (r.ok && (await r.json()).authenticated) {
        authenticated = true;
        connect();
        return;
      }
    } catch {}
    el("login").hidden = false;
  }
  setInterval(() => {
    if (el("login").hidden) freshness();
  }, 1000);
  start();
})();
