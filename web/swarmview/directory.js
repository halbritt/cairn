"use strict";
const agentLabel = /agent-[1-9][0-9]{0,18}(?![0-9A-Za-z_-])/g;
function agentEntry(label) {
  const a = document.createElement("a");
  a.href = "/agent/" + encodeURIComponent(label);
  a.textContent = label;
  a.dataset.agent = label;
  return a;
}

// Every agent label shown under root becomes a link to that agent's Station,
// whichever screen wrote it. A label inside a link, a control or the page
// heading stays text: the first two already lead somewhere, the heading is
// the entry itself.
function factoryAgentLinks(root) {
  // A form and its heading are skipped too: following a link there would
  // drop what the owner has typed.
  const skip =
    'a,button,input,textarea,select,label,summary,h1,form,[id$="-form"],[data-no-agent-link]';
  let focused = null;
  function place(link) {
    const container = link.closest("[id]");
    const same = [...container.querySelectorAll("a[data-agent]")].filter(
      (a) => a.dataset.agent === link.dataset.agent,
    );
    return {
      link,
      container: container.id,
      agent: link.dataset.agent,
      n: same.indexOf(link),
    };
  }
  function convert(text) {
    const value = text.nodeValue;
    agentLabel.lastIndex = 0;
    if (!agentLabel.test(value) || text.parentElement?.closest(skip)) return;
    const parts = document.createDocumentFragment();
    let from = 0;
    agentLabel.lastIndex = 0;
    for (let m = agentLabel.exec(value); m; m = agentLabel.exec(value)) {
      if (m.index && /[0-9A-Za-z_/:-]/.test(value[m.index - 1])) continue;
      parts.append(value.slice(from, m.index), agentEntry(m[0]));
      from = m.index + m[0].length;
    }
    if (!from) return;
    parts.append(value.slice(from));
    text.replaceWith(parts);
  }
  function scan(target) {
    if (target.nodeType === Node.TEXT_NODE) return convert(target);
    if (target.nodeType !== Node.ELEMENT_NODE || target.closest(skip)) return;
    const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
    const found = [];
    for (let n = walker.nextNode(); n; n = walker.nextNode()) found.push(n);
    found.forEach(convert);
  }
  root.addEventListener("focusin", (e) => {
    focused = e.target.matches?.("a[data-agent]") ? place(e.target) : null;
  });
  // Focus that the owner moved away is not taken back. Only a link that a
  // new render removed is still gone from the page a moment after it lost
  // focus; a link that is still there was left on purpose.
  root.addEventListener("focusout", (e) => {
    const link = e.target;
    setTimeout(() => {
      if (focused?.link === link && link.isConnected) focused = null;
    });
  });
  new MutationObserver((changes) => {
    for (const c of changes) {
      if (c.type === "characterData") scan(c.target);
      else c.addedNodes.forEach(scan);
    }
    // A screen that draws its rows again removes the link that had focus.
    if (!focused || document.activeElement !== document.body) return;
    const again = [
      ...(document
        .getElementById(focused.container)
        ?.querySelectorAll("a[data-agent]") || []),
    ].filter((a) => a.dataset.agent === focused.agent)[focused.n];
    again?.focus({ preventScroll: true });
    if (!again) focused = null;
  }).observe(root, { childList: true, subtree: true, characterData: true });
  scan(root);
}

function factoryDirectory({ el, node, set, age }) {
  document.body.classList.add("directory-page");
  set(document.querySelector("h1"), "Agent directory");
  document.title = "Agent directory · Cairn";
  for (const a of document.querySelectorAll("nav [aria-current]"))
    a.removeAttribute("aria-current");
  for (const a of document.querySelectorAll('nav [href="/agents"]'))
    a.setAttribute("aria-current", "page");
  const search = el("agent-search"),
    list = el("directory-list");
  const fields = [
    ["line", "Line"],
    ["model", "Model"],
    ["harness", "Harness"],
    ["host", "Host"],
    ["pane", "Herdr pane"],
  ];
  let snapshot;
  search.value = new URLSearchParams(location.search).get("q") || "";
  function cell(title, value, missing) {
    const c = node("div", value ? "" : "directory-missing");
    c.append(node("small", "", title), value || missing);
    return c;
  }
  function draw() {
    if (!snapshot) return;
    const query = search.value.trim().toLowerCase();
    const all = snapshot.agents || [];
    // Resolve sharing against the whole directory, even when search hides a peer.
    const paneCounts = new Map();
    for (const agent of all) {
      if (agent.pane) paneCounts.set(agent.pane, (paneCounts.get(agent.pane) || 0) + 1);
    }
    const rows = all.filter((a) =>
      [a.label, a.state, a.project, ...fields.map(([k]) => a[k])].some((v) =>
        (v || "").toLowerCase().includes(query),
      ),
    );
    list.replaceChildren();
    set(
      el("directory-count"),
      snapshot.invalid
        ? "Census not valid: " +
            snapshot.invalid +
            ". The directory lists no agent until the census is valid."
        : query
          ? rows.length + " of " + all.length + " online agents match"
          : all.length +
            " agents online. Stopped and offline agents are found by their ID.",
    );
    set(
      el("directory-panes"),
      snapshot.invalid || snapshot.panes === "live"
        ? ""
        : "Herdr panes are not readable now (pane reader " +
            (snapshot.panes || "waiting") +
            "), so no pane is shown.",
    );
    for (const a of rows) {
      const row = node("li", "directory-row");
      const identity = node("div", "directory-name");
      identity.append(agentEntry(a.label), node("small", "", a.state));
      row.append(identity);
      for (const [key, title] of fields)
        row.append(
          cell(
            title,
            key === "pane" && paneCounts.get(a.pane) > 1
              ? a.pane + " (shared by " + paneCounts.get(a.pane) + " agents)"
              : a[key],
            key === "pane"
              ? snapshot.panes === "live"
                ? "No matching pane"
                : "Not readable"
              : "Not reported",
          ),
        );
      const links = node("div", "directory-links");
      const inbox = node("a", "", "Inbox");
      inbox.href = "/agent/" + encodeURIComponent(a.label) + "#station-inbox";
      inbox.setAttribute("aria-label", "Inbox of " + a.label);
      const write = node("a", "", "Message");
      write.href =
        "/agent/" + encodeURIComponent(a.label) + "#station-controls";
      write.setAttribute("aria-label", "Message " + a.label + " through Cairn");
      links.append(inbox, " · ", write);
      row.append(links);
      list.append(row);
    }
    const wanted = /^(?:agent-)?([1-9][0-9]{0,18})$/.exec(query);
    if (wanted && !rows.some((a) => a.label === "agent-" + wanted[1])) {
      const p = node("li", "directory-lookup");
      p.dataset.noAgentLink = "";
      const entry = agentEntry("agent-" + wanted[1]);
      entry.textContent = "Open the record of agent-" + wanted[1];
      p.append(
        "agent-" + wanted[1] + " is not online. ",
        entry,
        " to see its last identity and its inbox, if Cairn has a session with that ID.",
      );
      list.append(p);
    } else if (!rows.length && !snapshot.invalid) {
      list.append(
        node(
          "li",
          "directory-lookup",
          all.length
            ? "No online agent matches. Search by agent ID to open a stopped or offline agent."
            : "No agent is online.",
        ),
      );
    }
  }
  search.addEventListener("input", () => {
    const address = new URL(location);
    if (search.value.trim()) address.searchParams.set("q", search.value.trim());
    else address.searchParams.delete("q");
    history.replaceState(null, "", address.pathname + address.search);
    draw();
  });
  search.form?.addEventListener("submit", (e) => e.preventDefault());
  return (data) => {
    const focus = document.activeElement
      .closest?.("#directory-list a")
      ?.getAttribute("href");
    snapshot = data;
    el("directory-screen").hidden = false;
    draw();
    if (focus)
      [...list.querySelectorAll("a")]
        .find((a) => a.getAttribute("href") === focus)
        ?.focus({ preventScroll: true });
  };
}
