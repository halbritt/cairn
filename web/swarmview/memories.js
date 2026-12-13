"use strict";
(() => {
  const el = (id) => document.getElementById(id);
  const search = el("memory-search"), kind = el("memory-kind");
  const limit = 25;
  const date = new Intl.DateTimeFormat(undefined, {
    year: "numeric", month: "short", day: "numeric",
    hour: "numeric", minute: "2-digit",
  });
  const label = (s) => s[0].toUpperCase() + s.slice(1);
  const access = (s) => s === "shareable" ? "Shareable" : "Local only";
  const api = (path, options) => fetch("/api/" + path, {
    cache: "no-store", mode: "same-origin", redirect: "error", ...options,
  });
  let session, csrf, pending, selected, offset = 0, nextOffset = 0, query = "";

  function node(tag, text, name) {
    const n = document.createElement(tag);
    n.textContent = text;
    if (name) n.className = name;
    return n;
  }

  // A new selection, search or sign-out supersedes every outstanding read.
  function cancel() {
    pending?.abort();
    pending = undefined;
  }

  function closeDetail() {
    cancel();
    selected?.removeAttribute("aria-current");
    selected = undefined;
    el("detail").hidden = el("record").hidden = el("copy-id").hidden = true;
    el("library").classList.remove("reading");
    for (const id of ["notice", "body", "kind", "stamp", "metadata"])
      el(id).replaceChildren();
  }

  function clear() {
    session?.abort();
    session = csrf = undefined;
    closeDetail();
    el("view").hidden = el("refresh").hidden = el("sign-out").hidden = true;
    el("token").value = search.value = "";
    kind.replaceChildren(new Option("All kinds", ""));
    for (const id of ["status", "results", "count", "visibility"])
      el(id).replaceChildren();
    offset = nextOffset = 0;
    query = "";
  }

  function signedOut(message) {
    clear();
    el("status").textContent = message;
    el("login").hidden = false;
  }

  async function read(path, params, render, fail) {
    cancel();
    pending = new AbortController();
    const { signal } = pending;
    try {
      const r = await api("swarm/memories" + path + "?" + params, { signal });
      if (signal.aborted) return;
      if (r.status === 401 || r.status === 403) {
        signedOut("Session ended. Sign in again.");
        return;
      }
      if (!r.ok) {
        fail(r.status);
        return;
      }
      const data = await r.json();
      if (!signal.aborted) render(data);
    } catch {
      if (!signal.aborted) fail();
    }
  }

  function showRecord(record) {
    el("notice").textContent = "";
    el("kind").textContent = label(record.kind);
    el("stamp").textContent = [
      date.format(new Date(record.written_at)),
      "Version " + record.version,
      access(record.sensitivity),
    ].join(" · ");
    el("body").textContent = record.body;
    const metadata = el("metadata");
    const field = (name, value) => metadata.append(node("dt", name), node("dd", value));
    field("Record ID", record.record_id);
    field("Writer", record.observed_writer);
    const { task_id, run_id } = record.scope;
    if (task_id && task_id !== "*") field("Task", task_id);
    if (run_id && run_id !== "*") field("Run", run_id);
    if ((!task_id || task_id === "*") && (!run_id || run_id === "*"))
      field("Scope", "Collection");
    el("record").hidden = el("copy-id").hidden = false;
  }

  function openDetail(button, version) {
    closeDetail();
    selected = button;
    button.setAttribute("aria-current", "true");
    el("detail").hidden = false;
    el("library").classList.add("reading");
    el("notice").textContent = "Loading memory…";
    button.scrollIntoView({ block: "nearest" });
    el("detail").scrollTop = 0;
    el("detail").focus();
    const params = new URLSearchParams({ id: button.dataset.id, version });
    read("/detail", params, showRecord, (status) => {
      el("notice").textContent = status === 404
        ? "This version is no longer available. Refresh the list."
        : "Could not load this memory. Select it again to retry.";
    });
  }

  el("back").onclick = () => {
    const button = selected;
    closeDetail();
    button.focus();
    button.scrollIntoView({ block: "nearest" });
  };
  el("copy-id").onclick = async () => {
    const button = selected;
    let message;
    try {
      await navigator.clipboard.writeText(button.dataset.id);
      message = "Record ID copied.";
    } catch {
      message = "Clipboard unavailable. Select the record ID below to copy it.";
    }
    if (button === selected) el("notice").textContent = message;
  };

  function row(record) {
    const item = document.createElement("li");
    const button = document.createElement("button");
    button.dataset.id = record.record_id;
    const time = node("time", date.format(new Date(record.written_at)));
    time.dateTime = record.written_at;
    button.append(
      node("span", label(record.kind), "kind"),
      node("span", record.summary, "preview"),
      node("span", access(record.sensitivity), "access " + record.sensitivity),
      time,
    );
    button.onclick = () => openDetail(button, record.version);
    item.append(button);
    return item;
  }

  function list(start = 0) {
    closeDetail();
    el("status").textContent = "";
    el("results").replaceChildren();
    el("count").textContent = "Loading…";
    el("previous").disabled = el("next").disabled = true;
    const q = search.value, filter = kind.value;
    if (q !== query) start = 0;
    if (new TextEncoder().encode(q).length > 256) {
      el("count").textContent = "";
      el("status").textContent = "Shorten your search to 256 UTF-8 bytes or fewer.";
      search.focus();
      return;
    }
    const params = new URLSearchParams({ q, kind: filter, offset: start, limit });
    read("", params, (page) => {
      query = q;
      offset = start;
      nextOffset = page.next_offset;
      el("visibility").textContent = page.local
        ? "Local and shareable memories · Newest first"
        : "Shareable memories only · Newest first";
      const kinds = new Set(page.kinds);
      if (filter) kinds.add(filter);
      kind.replaceChildren(new Option("All kinds", ""));
      for (const k of kinds) kind.add(new Option(label(k), k));
      kind.value = filter;
      const count = page.records.length;
      let summary = "Showing " + (start + 1) + "–" + (start + count);
      if (!count) summary = "No memories found";
      else if (!start && !page.more)
        summary = count === 1 ? "1 memory" : count + " memories";
      el("count").textContent = summary;
      el("previous").disabled = !offset;
      el("next").disabled = !page.more || nextOffset > 1000000;
      el("results").replaceChildren(...page.records.map(row));
      el("results").scrollTop = 0;
    }, () => {
      el("count").textContent = "Could not load memories. Try Refresh.";
    });
  }

  el("filters").onsubmit = (event) => {
    event.preventDefault();
    list();
  };
  kind.onchange = () => list();
  el("reset").onclick = () => {
    search.value = kind.value = "";
    list();
    search.focus();
  };
  el("refresh").onclick = () => list();
  el("previous").onclick = () => list(Math.max(0, offset - limit));
  el("next").onclick = () => list(nextOffset);

  async function start(token) {
    clear();
    el("login").hidden = true;
    session = new AbortController();
    const { signal } = session;
    try {
      const r = token ? await api("auth/login", {
        signal, method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ token }),
      }) : await api("auth/session", { signal });
      if (!r.ok) throw Error();
      const auth = await r.json();
      if (signal.aborted) return;
      if (!auth.authenticated && !auth.ok) {
        signedOut("");
        return;
      }
      csrf = auth.csrf_token;
      el("view").hidden = el("refresh").hidden = el("sign-out").hidden = false;
      list();
    } catch {
      if (!signal.aborted) signedOut("Sign-in failed.");
    }
  }
  el("login").onsubmit = (event) => {
    event.preventDefault();
    start(el("token").value);
  };
  el("sign-out").onclick = async () => {
    clear();
    el("status").textContent = "Signing out…";
    try {
      const r = await api("auth/session");
      if (!r.ok) throw Error();
      const auth = await r.json();
      if (auth.authenticated) {
        const logout = await api("auth/logout", {
          method: "POST", headers: { "X-CSRF-Token": auth.csrf_token },
        });
        if (!logout.ok) throw Error();
      }
      signedOut("Signed out.");
    } catch {
      el("status").textContent = "Sign-out failed. Try again.";
      el("sign-out").hidden = false;
    }
  };

  async function checkSession() {
    if (el("view").hidden || document.hidden) return;
    const { signal } = session;
    try {
      const r = await api("auth/session", { signal });
      if (!r.ok) throw Error();
      const auth = await r.json();
      // A different tab may have signed out. The tailnet can automatically
      // create a new session here, so compare the session-specific token too.
      if (!auth.authenticated || auth.csrf_token !== csrf) throw Error();
    } catch {
      if (!signal.aborted) signedOut("Session unavailable. Sign in again.");
    }
  }
  setInterval(checkSession, 30000);
  document.addEventListener("visibilitychange", checkSession);
  window.addEventListener("pagehide", clear);
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) start();
  });
  function initialToken() {
    const token = new URLSearchParams(location.hash.slice(1)).get("token");
    if (location.hash && location.hash !== "#main")
      history.replaceState(null, "", location.pathname + location.search);
    return token;
  }
  window.addEventListener("hashchange", () => {
    const token = initialToken();
    if (token) start(token);
  });
  start(initialToken());
})();
