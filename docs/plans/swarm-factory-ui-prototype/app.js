/* Prototype of the swarm view as a factory control room. Static: no network
   request, no build step, invented data from data.js. Screens are chosen by
   the address fragment: #plant, #needs, #needs-ROW, #capacity, #shift (the old
   #log still works), #line-ID (the old #line-NAME still works),
   #station-agent-N. */
(function () {
  'use strict';

  var D = null, stateName = 'normal', selNeed = null, logKind = 'all', shift = '8 hours', broken = false;
  var lastScreen = null, dlg = null, scrollMem = {}, popped = false, censusBad = false, failSet = null;
  var ORDER = ['needs', 'stalled', 'working', 'finished', 'idle'];
  var WORD = { needs: 'needs you', stalled: 'stalled', working: 'working', finished: 'finished', idle: 'idle' };
  var SRC = { assignment: 'the assignment that it owns', task: 'reported by the agent', prompt: 'first line of your prompt', request: 'the request that it holds',
    message: 'its last message', none: '' };
  var GROUPS = [
    ['answer', 'Answer', 'a question or a decision that only you can give'],
    ['unblock', 'Unblock', 'an agent waits for your turn in its pane'],
    ['look', 'Look at', 'something stopped; you decide whether to step in']];
  var GORDER = { answer: 0, unblock: 1, look: 2 };
  /* A value that looks like a secret. A field that carries one is left out
     whole; it is never masked in place. */
  var SECRET = /(api[_-]?key|token|secret|password|passwd|authorization)\s*[=:]\s*\S+|bearer\s+\S+|:\/\/[^\/\s@]+@|[\w.+-]+@[\w-]+\.[\w.-]+/i;
  /* The closed list of reasons for a failed source. Any other code is "other". */
  var REASON = { 'no-answer': 'no answer', 'timeout': 'timed out', 'denied': 'access refused', 'bad-data': 'answer not readable', 'other': 'failed, no further detail' };
  /* Outside destinations come only from these templates, with a checked reference. */
  var TEMPLATE = { tracker: ['tracker.example/items/{ref}', /^[A-Z]{2,10}-\d{1,6}$/], board: ['board.example/questions/{ref}', /^q-\d{1,6}$/], usage: ['usage.example/this-machine', null] };
  function dest(kind, ref) { var t = TEMPLATE[kind]; if (!t || (t[1] && !t[1].test(String(ref || '')))) { return null; } return t[0].replace('{ref}', ref || ''); }
  function pctOk(v) { return typeof v === 'number' && isFinite(v) && v >= 0 && v <= 100; }
  /* The projection: what may reach the page. It runs before anything is
     drawn. Order: fields that are not allowed are dropped; then every text
     that carries a secret-like value is left out whole and its owner is
     marked "withheld"; a row whose own text is withheld shows a fixed line. */
  function project(d) {
    d.stations.forEach(function (s) {
      delete s.link;
      s.helpers = s.helpers.map(function (x) { return { name: x.name, state: x.state }; });
      if (s.tracker && !dest('tracker', s.tracker)) { s.tracker = null; s.badRef = true; }
      if (s.ctx.known && !pctOk(s.ctx.pct)) { s.ctx = { known: false, invalid: true, reason: 'The reader gave a percentage outside 0 to 100, so the page does not show it' }; }
    });
    d.needs.forEach(function (n) { delete n.diag; if (n.board && !dest('board', n.board)) { n.board = null; } });
    d.log.forEach(function (e) { if (e.ref && !dest('tracker', e.ref)) { e.ref = null; } });
    Object.keys(d.observed).forEach(function (k) { var o = d.observed[k]; if (o.status === 'failed') { o.code = REASON[o.code] ? o.code : 'other'; } delete o.raw; delete o.reason; });
    d.quota.forEach(function (q) { q.windows.forEach(function (w) { w.bad = !pctOk(w.left); if (w.bad) { delete w.left; } }); });
    (function walk(o) {
      Object.keys(o).forEach(function (k) {
        var v = o[k];
        if (typeof v === 'string') { if (SECRET.test(v)) { o[k] = ''; o.withheld = true; } }
        else if (v && typeof v === 'object') { walk(v); }
      });
    })(d);
    return d;
  }
  var HELD = '<span class="muted">Text withheld: it carried a value that looks like a secret.</span>';
  function txt(o, k) { return o.withheld && !o[k] ? HELD : esc(o[k]); }
  var REDKIND = { 'Stalled': 1, 'Failed': 1, 'Timed out': 1, 'Stopped': 1 };
  var CAUSE = { 'turn-ended': ' agents have deliveries that failed: the turn ended before they were taken', 'queue-not-taken': ' agents have not taken the deliveries in their queue' };
  var LOGWORD = { turn: 'Turn finished', completed: 'Completed', decided: 'Decided', reply: 'Reply', started: 'Started', stopped: 'Stopped', handoff: 'Handoff', compaction: 'Compaction', you: 'You' };
  var BANDS = [['under 50%', 0, 50], ['50 to 75%', 50, 75], ['75 to 90%', 75, 90], ['90% and more', 90, 101]];

  function $(id) { return document.getElementById(id); }
  function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) { return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]; }); }
  function age(m) {
    if (m < 1) { return 'under 1 min'; }
    if (m < 60) { return m + ' min'; }
    if (m < 1440) { var h = Math.floor(m / 60), r = m % 60; return h + ' h' + (r ? ' ' + (r < 10 ? '0' : '') + r : ''); }
    return Math.floor(m / 1440) + ' d';
  }
  function secs(s) { return s < 90 ? s + ' s' : age(Math.round(s / 60)); }
  function plural(n, one, many) { return n + ' ' + (n === 1 ? one : (many || one + 's')); }
  function station(id) { for (var i = 0; i < D.stations.length; i++) { if (D.stations[i].id === id) { return D.stations[i]; } } return null; }
  function line(id) { for (var i = 0; i < D.lines.length; i++) { if (D.lines[i].id === id || D.lines[i].name === id) { return D.lines[i]; } } return null; }
  function lname(id) { var l = line(id); return l ? l.name : String(id).replace(/^(campaign|project):/, ''); }
  function ofLine(id) { return D.stations.filter(function (s) { return s.line === id; }); }
  function count(list) { var c = { needs: 0, stalled: 0, working: 0, finished: 0, idle: 0 }; list.forEach(function (s) { c[s.state]++; }); return c; }
  function sorted(list) { return list.slice().sort(function (a, b) { return ORDER.indexOf(a.state) - ORDER.indexOf(b.state) || a.since - b.since; }); }
  function phone() { return window.matchMedia('(max-width: 760px)').matches; }
  function failed(k) { return D.observed[k].status === 'failed'; }
  function panesFailed() { return failed('panes'); }
  function reasonWord(k) { return REASON[D.observed[k].code] || REASON.other; }
  /* Actions with an effect need: counts that add up, a connection, a store
     that is readable, and a snapshot that is healthy, of this scope, of the
     stream's epoch and fresh. A failure of another source does not turn
     them off, and the recovery of the store does not clear another failure. */
  function snapWhy() {
    var L = D.live, sn = L.snapshot, st = D.observed.store;
    if (!L.connected) { return 'the page is not live'; }
    if (!st || st.status !== 'ok') { return 'the store of agents and deliveries is not readable'; }
    if (!sn || sn.healthy !== true || sn.store !== 'ok') { return 'the last snapshot failed, or it does not say that the store is healthy'; }
    if (typeof sn.scope !== 'string' || sn.scope !== L.scope) { return 'the last snapshot is of another scope'; }
    if (typeof sn.epoch !== 'number' || sn.epoch !== L.streamEpoch) { return 'the last snapshot is of an older stream'; }
    if (typeof sn.age !== 'number' || !isFinite(sn.age) || sn.age < 0) { return 'the last snapshot has no valid age'; }
    if (sn.age > L.maxAge) { return 'the last snapshot is too old'; }
    return '';
  }
  /* Counts that do not add up turn off only the actions that depend on
     which agent is which. Reading one message and acknowledging the oldest
     delivery to the owner depend on the store and the snapshot alone. */
  var IDENT = { write: 1, cancel: 1, waitcancel: 1, reply: 1 };
  function offWhy(type) { return censusBad && (!type || IDENT[type]) ? 'the counts of this page do not add up' : snapWhy(); }
  function actionsOn(type) { return !offWhy(type); }
  function offText() {
    return censusBad && !snapWhy() ? 'Actions that depend on which agent is which are off: the counts of this page do not add up. Reading one message and acknowledging the oldest delivery to you stay on.'
      : 'Actions with an effect are off: ' + (snapWhy() || offWhy()) + '. They come back with the first fresh snapshot' + (censusBad ? ' whose counts add up.' : '.');
  }
  function stateWord(s) { return s.selfReported && s.state === 'working' ? 'busy' : WORD[s.state]; }

  /* ---------- census and its self-check ---------- */
  function historic(s) { return s.ctx.known && s.ctx.measured >= 1440; }
  function freshCtx(s) { return s.ctx.known && s.ctx.measured < 1440; }
  function risk(s) { return freshCtx(s) && s.ctx.pct >= 90; }
  function bySubscription() {
    var rows = D.quota.map(function (q) { return { account: q.account, n: 0 }; }), unknown = 0;
    D.stations.forEach(function (s) {
      if (!s.account) { unknown++; return; }
      var r = rows.filter(function (x) { return x.account === s.account; })[0];
      /* A known binding stays when the service gives no row for the account. */
      if (!r) { r = { account: s.account, n: 0, noReading: true, harness: s.harness }; rows.push(r); }
      r.n++;
    });
    return { rows: rows, unknown: unknown };
  }
  function bands() {
    var b = BANDS.map(function () { return 0; }), hist = 0, unk = 0;
    D.stations.forEach(function (s) {
      if (!s.ctx.known) { unk++; } else if (historic(s)) { hist++; }
      else { BANDS.forEach(function (x, i) { if (s.ctx.pct >= x[1] && s.ctx.pct < x[2]) { b[i]++; } }); }
    });
    return { b: b, historic: hist, unknown: unk };
  }
  function censusCompute() {
    var errs = [], ids = {}, total = D.stations.length, inLines = 0, inStates = 0, c = count(D.stations);
    D.stations.forEach(function (s) {
      if (ids[s.id]) { errs.push(s.id + ' is listed twice'); } ids[s.id] = 1;
      if (!line(s.line)) { errs.push(s.id + ' is in a line that the page does not list: ' + s.line); }
    });
    D.lines.forEach(function (l) { inLines += ofLine(l.id).length; });
    ORDER.forEach(function (k) { inStates += c[k]; });
    if (inLines !== total) { errs.push('the lines hold ' + inLines + ' agents, the total is ' + total); }
    if (inStates !== total) { errs.push('the states hold ' + inStates + ' agents, the total is ' + total); }
    var sub = bySubscription(), inSubs = sub.unknown; sub.rows.forEach(function (r) { inSubs += r.n; });
    if (inSubs !== total) { errs.push('the subscriptions hold ' + inSubs + ' agents, the total is ' + total); }
    var bd = bands(), inBands = bd.historic + bd.unknown; bd.b.forEach(function (n) { inBands += n; });
    if (inBands !== total) { errs.push('the context bands hold ' + inBands + ' agents, the total is ' + total); }
    D.needs.forEach(function (n) { var w = {}; waiters(n).forEach(function (x) { if (w[x.id] || !station(x.id)) { errs.push('row ' + n.id + ' has a waiter that is not one online agent'); } w[x.id] = 1; }); });
    if (D.state === 'hundred' && (total !== 100 || D.lines.length !== 13)) { errs.push('the state "100 agents" has ' + total + ' agents in ' + D.lines.length + ' lines'); }
    var res = { ok: !errs.length, errors: errs, total: total, lines: D.lines.length, inLines: inLines, inStates: inStates, inSubscriptions: inSubs, inBands: inBands, unknownSubscription: sub.unknown };
    return res;
  }
  function censusShow(res) {
    window.SFUcensus = res;
    document.documentElement.setAttribute('data-census', res.ok ? 'ok' : 'fail');
    var box = $('selfcheck');
    if (res.ok) { box.hidden = true; box.innerHTML = ''; }
    else {
      console.error('Census self-check failed: ' + res.errors.join('; '));
      box.hidden = false;
      box.innerHTML = '<strong>The counts on this page do not add up.</strong> <span>' + esc(res.errors.join('. ')) + '. The page shows no current total. Actions that depend on which agent is which are off. You can still browse, read one message and acknowledge the oldest delivery to you.</span>';
    }
  }

  /* ---------- needs you ---------- */
  /* Waiting: distinct online agents with a directed request that has no reply
     yet, or with a registered wait. Read from the agents' own records. */
  function waiters(n) {
    var out = [], ids = n.members ? n.members.map(function (m) { return m.id; }) : [n.id];
    D.stations.forEach(function (s) {
      var how = null, ref = '';
      s.asked.forEach(function (a) { if (ids.indexOf(a.need) >= 0) { how = 'asked, no reply yet'; ref = a.id || ''; } });
      s.regWaits.forEach(function (a) { if (ids.indexOf(a.need) >= 0 && !how) { how = 'registered wait'; ref = a.id || ''; } });
      if (how) { out.push({ id: s.id, how: how, ref: ref }); }
    });
    return out;
  }
  /* A gate is an open decision or question for the owner. The page reads
     that from the gates of the lines, not from the wording of a row. */
  function gateIds() { var g = {}; D.lines.forEach(function (l) { (l.gates || []).forEach(function (x) { if (x.owner === 'you' && x.need) { g[x.need] = 1; } }); }); return g; }
  /* One row for one source: rows with the same typed key are one row. Then
     rows with the same cause are one group. The order is fixed here, before
     any screen cuts the list: gates first, then the number of distinct
     agents waiting, then the group, then the newest, then the key. */
  function needItems() {
    var by = {}, out = [], seen = {}, gates = gateIds(), rows = [];
    D.needs.forEach(function (n) { n.key = n.key || 'row:' + n.id; if (!seen[n.key]) { seen[n.key] = 1; rows.push(n); } });
    rows.forEach(function (n) { if (n.cause) { (by[n.cause] = by[n.cause] || []).push(n); } });
    rows.forEach(function (n) {
      var g = n.cause && by[n.cause].length > 1 ? by[n.cause] : null;
      if (!g) { out.push(n); return; }
      if (g[0] !== n) { return; }
      out.push({ id: 'g-' + n.cause, key: 'cause:' + n.cause, group: n.group, kind: n.kind, members: g, cause: n.cause, title: g.length + (CAUSE[n.cause] || ' rows with the same cause'),
        age: g.reduce(function (m, x) { return Math.max(m, x.age); }, 0), newest: g.reduce(function (m, x) { return Math.min(m, x.age); }, 1e9), acts: [],
        detail: 'These ' + g.length + ' rows have the same cause, so the page shows them as one row. Each one keeps its own key, its own delivery and its own detail.' });
    });
    out.forEach(function (n) { n.w = waiters(n); n.gate = !n.members && !!gates[n.id]; if (!n.members) { n.newest = n.age; } });
    return out.sort(function (a, b) {
      return (b.gate - a.gate) || (b.w.length - a.w.length) || (GORDER[a.group] - GORDER[b.group]) || (a.newest - b.newest) || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0);
    });
  }
  function standingCount() { return D.standing.reduce(function (m, g) { return m + g.count; }, 0); }
  function sev(n) { return REDKIND[n.kind] ? 'red' : 'amber'; }
  function where(n) { return n.members ? plural(n.members.length, 'agent') + ' · oldest ' + age(n.age) : lname(n.line) + ' · ' + n.station; }
  /* Where the owner answers a gate, in words. The row is the target; the
     detail has the action, and an outside address comes from a template. */
  function handoff(n, short) {
    if (!n.gate) { return ''; }
    if ((n.acts || []).indexOf('board') >= 0) { return 'Answer on the board' + (!short && !n.board ? ' of ' + lname(n.line) : ''); }
    return (short ? 'Write to ' : 'Write your ' + (n.kind === 'Decision' ? 'decision' : 'answer') + ' to ') + n.station + (station(n.station) ? '' : ' (not online)');
  }
  function needRow(n) {
    var cur = selNeed === n.id || (n.members && n.members.some(function (m) { return m.id === selNeed; }));
    return '<li><a class="row need-row' + (cur ? ' sel' : '') + (n.gate ? ' is-gate' : '') + '" href="#needs-' + n.id + '" data-key="' + esc(n.key) + '"' + (cur ? ' aria-current="true"' : '') + '>' +
      '<span class="kind k-' + sev(n) + '">' + esc(n.kind) + '</span>' +
      '<span class="title">' + esc(n.title) + '</span>' +
      '<span class="handoff">' + esc(handoff(n, phone())) + '</span>' +
      '<span class="where clip muted">' + esc(where(n)) + '</span>' +
      '<span class="age num">' + (n.age >= 1440 ? 'open ' : '') + age(n.age) + '</span>' +
      '<span class="wait-n">' + (n.w.length ? '<b>' + n.w.length + '</b> waiting' : '<span class="muted">no waiter</span>') + '</span></a></li>';
  }
  function findNeed(id) {
    var items = needItems(), i, j;
    for (i = 0; i < items.length; i++) { if (items[i].id === id || items[i].key === id) { return items[i]; } }
    for (i = 0; i < items.length; i++) { for (j = 0; items[i].members && j < items[i].members.length; j++) { if (items[i].members[j].id === id) { var m = items[i].members[j]; m.w = waiters(m); m.partOf = items[i]; return m; } } }
    return null;
  }
  function linkLine(id) { return line(id) ? '<a href="#line-' + id + '">' + esc(lname(id)) + '</a>' : esc(lname(id)); }
  function who(id) { return id === 'you' ? '<b class="amber">you</b>' : station(id) ? '<a class="mono" href="#station-' + id + '">' + id + '</a>' : '<span class="mono">' + id + '</span> <span class="muted">(not online)</span>'; }
  function detail(n) {
    if (!n) { return '<h2 id="detail-h">No row is selected</h2><p>Choose a row of the list to see its detail here.</p>'; }
    var h = '<span class="kind k-' + sev(n) + '">' + esc(n.kind) + '</span><h2 id="detail-h" tabindex="-1">' + esc(n.title) + '</h2>';
    if (n.members) {
      h += '<p>' + esc(n.detail) + '</p><ul class="plain">' + n.members.map(function (m) { return '<li><a href="#needs-' + m.id + '">' + esc(m.title) + '</a> <span class="muted">' + esc(lname(m.line)) + ' · ' + age(m.age) + '</span></li>'; }).join('') + '</ul>';
    } else {
      h += '<p>' + linkLine(n.line) + ' · ' + who(n.station) + ' · ' + (n.age >= 1440 ? 'open for ' : 'for ') + age(n.age) + '</p><p>' + txt(n, 'detail') + '</p>';
      if (n.gate) { h += '<p class="src">An open question or decision for you. It stays in the list until it is settled, expired or given to another person.</p>'; }
      if (n.deliveries) {
        h += '<p class="sublabel">' + plural(n.deliveries.length, 'delivery', 'deliveries') + ' of this row, each with its own ID</p><ul class="plain">' + n.deliveries.map(function (id) {
          var m = delivery(id);
          return '<li><span class="mono">' + id + '</span> ' + (m ? 'from ' + who(m.from) + ' · ' + m.state + ' · <span class="muted">final: it cannot be cancelled</span> ' + actBtn('read', id, 'Read ' + id) : '<span class="muted">not in what the page has read</span>') + '</li>';
        }).join('') + '</ul>';
      }
      if (n.partOf) { h += '<p>One of <a href="#needs-' + n.partOf.id + '">' + n.partOf.members.length + ' rows with the same cause</a>.</p>'; }
    }
    h += '<p class="src">Key of this row: <span class="mono">' + esc(n.key) + '</span></p>';
    h += n.w.length ? '<p class="sublabel">Waiting (' + n.w.length + ')</p><ul class="plain">' + n.w.map(function (w) { return '<li>' + who(w.id) + ' <span class="muted">' + w.how + (w.ref ? ' · ' + w.ref : '') + '</span></li>'; }).join('') + '</ul>'
      : '<p class="muted">No online agent has asked with no reply yet, and none has a registered wait on this row.</p>';
    var onBoard = (n.acts || []).indexOf('board') >= 0;
    if (onBoard) {
      h += '<p class="board-way"><b>' + (n.board ? 'Answer on the board.' : 'Answer on the board at home.') + '</b> ' + (n.board ? 'A question of the board has one place for its answer.' : 'The page has no checked address for this question, so it gives no link.') + ' This page offers no reply and no message to the agent for it.</p>';
    }
    var a = (onBoard ? ['board'] : n.acts || []).map(function (t, i) {
      var arg = t === 'ack' || t === 'cancel' ? n.delivery : t === 'board' ? n.id : n.station;
      return actBtn(t, arg, t === 'write' ? (n.gate ? 'Write your answer to ' : 'Write to ') + n.station : t === 'board' && !n.board ? 'Where to answer' : null, i === 0);
    });
    if (!n.members && station(n.station)) { a.push('<a class="btn ghost" href="#station-' + n.station + '">Open ' + n.station + '</a>'); }
    return h + actions(a);
  }

  /* ---------- actions: each one opens its own preview ---------- */
  var ACTLABEL = { write: 'Write or replace my notice', ack: 'Acknowledge', read: 'Read this message', waitcancel: 'Cancel this wait', cancel: 'Cancel one delivery', reply: 'Reply', board: 'Open the question on the board', usage: 'Open the usage page', tracker: 'Open in the tracker' };
  /* Links out only read. They stay on when the page is not live. */
  var BROWSE = { usage: 1, tracker: 1, board: 1 };
  function inCampaign(id) { var s = station(id), l = s ? line(s.line) : null; return !!(l && l.kind === 'campaign'); }
  function delivery(id) { return D.messages.filter(function (m) { return m.id === id; })[0] || null; }
  function isFinal(m) { return !/not taken/.test(m.state) && m.state !== 'leased'; }
  function findWait(id) { var out = null; D.stations.forEach(function (s) { s.regWaits.forEach(function (w) { if (w.id === id) { out = { s: s, w: w }; } }); }); return out; }
  function findGroup(id) { var out = null; D.stations.forEach(function (s) { s.fanin.forEach(function (f) { if (f.group === id) { out = { s: s, f: f }; } }); }); return out; }
  /* Why an operation is not available for this target. Empty: it is available. */
  function notAvail(type, arg) {
    var m, w;
    if (type === 'write') { return !station(arg) ? 'not online' : inCampaign(arg) ? '' : 'in no campaign'; }
    /* A reply from this page is a proposed operation: it needs an owner decision for every agent. */
    if (type === 'reply') { return !station(arg) ? 'not online' : 'needs an owner decision'; }
    if (type === 'cancel') { m = delivery(arg); return !m ? 'not read' : isFinal(m) ? 'final' : m.state === 'leased' ? 'under a lease' : (line(m.line) || {}).kind === 'campaign' ? '' : 'in no campaign'; }
    if (type === 'waitcancel') { w = findWait(arg); return !w ? 'not open any more' : inCampaign(w.s.id) ? '' : 'in no campaign'; }
    return '';
  }
  function actBtn(type, arg, label, primary) {
    var off = !actionsOn(type) && !BROWSE[type], na = notAvail(type, arg);
    return '<button type="button" class="' + (primary && !na ? '' : 'ghost') + (na ? ' na' : '') + '" data-act="' + type + '" data-arg="' + esc(arg || '') + '"' + (na ? ' data-na="' + esc(na) + '"' : '') + (off ? ' disabled' : '') + '>' + esc(label || ACTLABEL[type]) + (na ? ' <span class="na-why">· not available: ' + esc(na) + '</span>' : '') + '</button>';
  }
  function actions(list) {
    if (!list.length) { return ''; }
    return '<div class="actions">' + list.join('') + '</div>' + (actionsOn() ? '' : '<p class="off-note">' + offText() + '</p>');
  }
  function fifo() {
    var inbox = D.messages.filter(function (x) { return x.to === 'you'; }).sort(function (a, b) { return a.t < b.t ? -1 : 1; });
    return { inbox: inbox, next: inbox.filter(function (x) { return x.state !== 'leased'; })[0] || null };
  }
  function preview(type, arg) {
    var s = station(arg), l = s ? line(s.line) : null, m, h = '', q, dd = '';
    var proto = '<p class="proto-note">Prototype: this is a preview with invented data. Nothing is sent.</p>';
    var owner3 = ' This is part of owner decision 3: write, cancel and reply for agents in no campaign.';
    if (type === 'write') {
      if (!s) { return ['Write to ' + arg, '<p>' + esc(arg) + ' is not online, so there is nobody to write to.</p>']; }
      if (!l || l.kind !== 'campaign') {
        return ['Write to ' + s.id + ': not available today', '<p><b>Not available today.</b> ' + s.id + ' is in no campaign. Writing from this page to an agent in no campaign, or replacing a notice for it, needs an owner decision.' + owner3 + '</p><p>Today you can write to it in its pane: ' + esc(pane(s)) + '.</p>' + proto];
      }
      var mine = D.messages.filter(function (x) { return x.from === 'you' && x.to === s.id && /not taken/.test(x.state); })[0];
      return ['Write to ' + s.id + ' or replace my notice', '<p>To <b class="mono">' + s.id + '</b>, a member of the campaign ' + esc(l.name) + '. One recipient. This operation exists today for members of a campaign.</p>' +
        '<label class="field"><span>Your message</span><textarea rows="3" id="w-text" placeholder="Write here"></textarea></label>' +
        (mine ? '<p><b>Replace my notice.</b> Your notice <span class="mono">' + mine.id + '</span> of ' + mine.t + ' is still in its queue, not taken. You can replace it: the old notice is withdrawn and the new one takes its place. The agent then gets one notice from you, not two.</p>'
          : '<p><b>Replace my notice:</b> nothing to replace. You have no notice in the queue of ' + s.id + '. A notice that the agent has taken cannot be replaced.</p>') +
        '<p>The agent does not get it at once. It is delivered at the next turn of the agent. If the agent takes no turn, the message waits in its queue and its age shows on this page.</p>' +
        '<div class="actions"><button type="button" disabled>Send as a new notice (off in the prototype)</button>' + (mine ? '<button type="button" class="ghost" disabled>Replace notice ' + mine.id + ' (off in the prototype)</button>' : '') + '</div>' + proto];
    }
    if (type === 'read') {
      m = delivery(arg);
      if (!m) { return ['Read one message', '<p>This delivery is not in what the page has read.</p>' + proto]; }
      return ['Read message ' + m.id, '<p>You open this one message on purpose. The scope is the delivery <b class="mono">' + m.id + '</b> and nothing else.</p><dl class="kv"><dt>Delivery</dt><dd class="mono">' + m.id + '</dd><dt>From</dt><dd class="mono">' + m.from + '</dd><dt>To</dt><dd class="mono">' + m.to + '</dd><dt>Line</dt><dd>' + esc(lname(m.line)) + '</dd><dt>Sent</dt><dd>' + m.kind + ' of ' + m.t + '</dd><dt>State</dt><dd>' + m.state + '</dd><dt>Body</dt><dd class="msg-body">' + (m.body || (m.withheld && m.body === '') ? txt(m, 'body') : '<span class="muted">The body is not in what the page has read. The summary of the row is not shown in its place.</span>') + '</dd></dl>' +
        '<p>The page reads at most 2,000 characters of one message. It does not keep the text: the text is dropped when you close this, when the state of the page changes, or when your session ends. Reading does not acknowledge the delivery, does not reply to it and does not change its state.</p>' + proto];
    }
    if (type === 'ack') {
      var F = fifo(), older = 0;
      if (!F.inbox.length) { return ['Acknowledge', '<p>No delivery to you is open.</p>' + proto]; }
      h = '<p><b>Only the oldest delivery to you can be acknowledged.</b> Your inbox is first in, first out. A delivery under a lease, for example while an acknowledgement is tried again, keeps its place and is passed over until the lease ends, so the next eligible delivery is still reachable.</p>' +
        '<p>An acknowledgement is not a reply: the sender still has no answer. A reply is not an acknowledgement: the delivery stays here until you acknowledge it.</p><ol class="fifo">' +
        F.inbox.map(function (x) {
          var row = '<li' + (x.id === arg ? ' class="sel"' : '') + ' data-id="' + x.id + '"><span class="num muted">' + x.t + '</span> <span class="mono">' + x.id + '</span> · ' + x.kind + ' from <span class="mono">' + x.from + '</span>' + (x.id === arg ? ' · <b>this row</b>' : '');
          if (x.state === 'leased') { row += '<div class="muted">Under a lease: ' + esc(x.lease) + '. Not eligible now. It keeps its place.</div>'; }
          else if (x === F.next) { row += '<div><button type="button" disabled>Acknowledge ' + x.id + ', the oldest eligible (off in the prototype)</button> ' + actBtn('read', x.id, 'Read ' + x.id + ' first') + '</div>'; older++; }
          else { row += '<div class="muted">Not yet: ' + plural(older, 'older eligible delivery comes', 'older eligible deliveries come') + ' first.</div>'; older++; }
          return row + '</li>';
        }).join('') + '</ol>';
      return ['Acknowledge: first in, first out', h + proto];
    }
    if (type === 'cancel') {
      m = delivery(arg);
      if (!m) { return ['Cancel one delivery', '<p>This delivery is not in what the page has read.</p>' + proto]; }
      if (isFinal(m)) { return ['Cancel delivery ' + m.id + ': not possible', '<p>This delivery cannot be cancelled: its state is "' + m.state + '". Only a delivery that is still in a queue can be cancelled.</p>' + proto]; }
      if (m.state === 'leased') { return ['Cancel delivery ' + m.id + ': not available now', '<p><b>Not available now.</b> The delivery <span class="mono">' + m.id + '</span> to ' + m.to + ' is under a lease: ' + esc(m.lease) + '. A delivery under a lease cannot be cancelled. When the lease ends, the page shows its new state.</p>' + proto]; }
      if ((line(m.line) || {}).kind !== 'campaign') { return ['Cancel delivery ' + m.id + ': not available today', '<p><b>Not available today.</b> The recipient ' + m.to + ' is in no campaign. Cancelling a delivery to an agent in no campaign needs an owner decision.' + owner3 + '</p>' + proto]; }
      q = m.group ? findGroup(m.group) : null;
      if (q) {
        var fc = fanCount(q.s.id, q.f), sib = D.messages.filter(function (x) { return x.group === m.group && x.id !== m.id; });
        dd = '<dt>Group</dt><dd><span class="mono">' + m.group + '</span> · ' + esc(q.f.what) + ' · ' + fc.admitted + ' admitted members · ' + fc.counted + ' replied</dd>' +
          '<dt>Siblings</dt><dd>' + sib.map(function (x) { return '<span class="mono">' + x.id + '</span> to ' + x.to + ' · ' + x.state; }).join('<br>') + '<br>This cancel does not change them.</dd>' +
          '<dt>Its reply</dt><dd>Now a reply of ' + m.to + ' would count. After the cancel it does not count. ' + m.to + ' stays a member of the group and stays in its count, as cancelled: the group is then ' + fc.counted + ' of ' + fc.admitted + ' replied, ' + (fc.cancelled.length + 1) + ' cancelled.</dd>';
      } else { dd = '<dt>Group</dt><dd>None. This request has one recipient and no siblings.</dd>'; }
      return ['Cancel delivery ' + m.id, '<p>A cancel is for one delivery to one recipient. Check it before you cancel.</p><dl class="kv"><dt>Delivery</dt><dd><span class="mono">' + m.id + '</span> · ' + m.kind + ' of ' + m.t + '</dd><dt>From</dt><dd class="mono">' + m.from + '</dd><dt>Recipient</dt><dd><span class="mono">' + m.to + '</span> (one recipient), a member of the campaign ' + esc(lname(m.line)) + '</dd><dt>State now</dt><dd>' + m.state + '</dd>' + dd + '<dt>After the cancel</dt><dd>' + m.to + ' never gets it. ' + (m.from === 'you' ? 'It is your own notice, so nobody else is told.' : m.from + ' is told that the operator cancelled it.') + '</dd><dt>Who may cancel</dt><dd>You, as the operator of the campaign. If the state has changed when you confirm, nothing is cancelled and the page shows the new state.</dd></dl>' +
        '<div class="actions"><button type="button" disabled>Cancel delivery ' + m.id + ' (off in the prototype)</button></div>' + proto];
    }
    if (type === 'waitcancel') {
      var fw = findWait(arg);
      if (!fw) { return ['Cancel wait ' + arg + ': not possible', '<p>This wait is not open any more, so there is nothing to cancel.</p>' + proto]; }
      if (!inCampaign(fw.s.id)) { return ['Cancel wait ' + arg + ': not available today', '<p><b>Not available today.</b> The wait belongs to ' + fw.s.id + ', which is in no campaign. Cancelling its wait needs an owner decision.' + owner3 + '</p>' + proto]; }
      return ['Cancel wait ' + arg, '<p>A cancel is for one registered wait of one agent. Check it before you cancel.</p><dl class="kv"><dt>Wait</dt><dd class="mono">' + esc(arg) + '</dd><dt>Owner</dt><dd><span class="mono">' + fw.s.id + '</span>, a member of the campaign ' + esc(lname(fw.s.line)) + '. The wait belongs to this agent.</dd><dt>Waits on</dt><dd class="mono">' + fw.w.on + '</dd><dt>Open for</dt><dd>' + age(fw.w.since) + '</dd><dt>After the cancel</dt><dd>The wait ends. ' + fw.s.id + ' learns it at its next turn. No delivery is cancelled, and what ' + fw.w.on + ' holds does not change.</dd><dt>Who may cancel</dt><dd>You, as the operator of the campaign. If the wait has ended when you confirm, nothing is cancelled.</dd></dl>' +
        '<div class="actions"><button type="button" disabled>Cancel wait ' + esc(arg) + ' (off in the prototype)</button></div>' + proto];
    }
    if (type === 'reply') {
      var member = !!(s && l && l.kind === 'campaign');
      return ['Reply to ' + (s ? s.id : 'the agent') + ': not available today', '<p><b>Not available today.</b> A reply from this page that names its request needs an owner decision. That is so for a member of a campaign and for an agent in no campaign.' + owner3 + '</p><p>Today you can answer ' + (s ? 'in the pane of ' + s.id + ' (' + esc(pane(s)) + ')' : 'in the pane of the agent') + (member ? ', write a notice to it from this page,' : ',') + ' or acknowledge the delivery. An acknowledgement is not a reply, and a notice is not a reply that names its request.</p>' + proto];
    }
    var stale = actionsOn() ? '' : '<p>The page is not live. This is the last known destination. It may have changed.</p>';
    if (type === 'board') {
      var n = findNeed(arg), d1 = n && n.board ? dest('board', n.board) : null;
      if (d1) { return ['Open question ' + n.board + ' on the board', '<p>This leaves the page. The exact target is known: question <b class="mono">' + n.board + '</b> on the board of ' + esc(lname(n.line)) + '. You answer it there. This page writes nothing.</p><p class="mono">' + esc(d1) + '</p><p>The address comes from the template of the server for board questions. It carries the number of the question and nothing else.</p>' + stale + proto]; }
      return ['Open the board: the exact question is not known', '<p><b>Answer on the board at home.</b> The page knows that a question is open on the board of the line ' + esc(n ? lname(n.line) : '') + ', but not its number, and it has no checked address for it. So it gives no link. Find the question on the board.</p>' + stale + proto];
    }
    if (type === 'tracker') {
      var d2 = dest('tracker', arg);
      if (!d2) { return ['Tracker item: not available', '<p>The reference is not a valid item number, so the page builds no link.</p>' + proto]; }
      return ['Open ' + arg + ' in the tracker', '<p>This leaves the page and opens the item <b class="mono">' + esc(arg) + '</b> in the tracker. The link carries the item number and nothing else.</p><p class="mono">' + esc(d2) + '</p><p>The address comes from the template of the server for tracker items.</p>' + stale + proto];
    }
    return ['Open the usage page', '<p>This leaves the page and opens the usage page of this machine. It has the detail by day and by subscription. The link carries no data from this page.</p><p class="mono">' + esc(dest('usage')) + '</p>' + proto];
  }

  /* ---------- the dialog: phone sheet and action previews ---------- */
  var BEHIND = ['strip', 'sources', 'banner', 'selfcheck', 'main', 'tabs-bottom'];
  function openDialog(title, body, opener, kind) {
    var sh = $('sheet');
    sh.innerHTML = '<div class="sheet-head"><h2 id="sheet-h" tabindex="-1">' + esc(title) + '</h2><button type="button" class="ghost" data-close="1">Close</button></div><div class="sheet-body">' + body + '</div>';
    sh.hidden = false; $('scrim').hidden = false;
    BEHIND.forEach(function (id) { var e = $(id); if (e) { e.inert = true; e.setAttribute('aria-hidden', 'true'); } });
    dlg = { opener: opener, kind: kind };
    $('sheet-h').focus();
  }
  function closeDialog(silent) {
    if (!dlg) { return; }
    var d = dlg; dlg = null;
    $('sheet').hidden = true; $('sheet').innerHTML = ''; $('scrim').hidden = true;
    BEHIND.forEach(function (id) { var e = $(id); if (e) { e.inert = false; e.removeAttribute('aria-hidden'); } });
    if (d.kind === 'need' && /^#needs-/.test(location.hash)) { history.replaceState(null, '', '#needs'); }
    if (silent) { return; }
    var back = typeof d.opener === 'string' ? findByKey(d.opener) : d.opener;
    if (back && document.contains(back)) { back.focus(); } else { $('main').focus(); }
  }
  function focusables(root) { return Array.prototype.filter.call(root.querySelectorAll('a[href], button:not([disabled]), select, textarea, input, summary, [tabindex="0"]'), function (e) { return e.offsetParent !== null; }); }
  function keyOf(e) { return e.getAttribute('data-k') || e.id || (e.tagName + '|' + (e.getAttribute('href') || '') + '|' + (e.getAttribute('data-act') || '') + '|' + (e.getAttribute('data-arg') || '')); }
  function findByKey(k) { var f = $('main').querySelectorAll('a[href], button, summary, select, [tabindex]'); for (var i = 0; i < f.length; i++) { if (keyOf(f[i]) === k) { return f[i]; } } return null; }

  /* ---------- parts ---------- */
  function mk(state) { return '<i class="mk mk-' + state + '"></i>'; }
  function marks(list, cap) {
    var more = cap && list.length > cap ? list.length - cap : 0;
    return '<span class="marks" aria-hidden="true">' + (more ? list.slice(0, cap) : list).map(function (s) { return mk(s.state); }).join('') + (more ? '<span class="more-n">+' + more + '</span>' : '') + '</span>';
  }
  function pane(s) { var m = /^w(\d+):p(\d+)$/.exec(s.pane); return m ? 'Herdr #' + m[1] + ' · tab ' + m[2] : s.pane; }
  function summary(st) { var c = count(st); return ORDER.filter(function (k) { return c[k]; }).map(function (k) { return c[k] + ' ' + (k === 'working' && panesFailed() ? 'busy' : WORD[k]); }).join(', '); }
  function ctxAge(s) { return 'measured ' + age(s.ctx.measured) + ' ago' + (failed('windows') ? ', reader failed at ' + D.observed.windows.at : ''); }
  function ctxCell(s) {
    if (!s.ctx.known) { return '<span class="muted">not known</span>'; }
    if (historic(s)) { return '<span class="muted">' + s.ctx.pct + '% used · historic, ' + ctxAge(s) + '</span>'; }
    var wb = failed('windows'), hot = risk(s) && !wb;
    return '<span class="ctxbar' + (hot ? ' hot' : '') + (wb ? ' unk' : '') + '" aria-hidden="true">' + (wb ? '' : '<i style="width:' + s.ctx.pct + '%"></i>') + '</span><span class="num' + (hot ? ' red' : '') + '">' + (hot ? '<b>' : '') + s.ctx.pct + '% used' + (hot ? '</b>' : '') + '</span>' + (failed('windows') ? '<span class="muted"> · last good</span>' : '') +
      '<div class="src">' + ctxAge(s) + (s.ctx.compactions ? ' · ' + plural(s.ctx.compactions, 'compaction') : '') + '</div>';
  }
  function refBtn(ref) { return ref && dest('tracker', ref) ? '<button type="button" class="ref" data-act="tracker" data-arg="' + ref + '">' + ref + '</button>' : ''; }
  function logRow(e) {
    return '<li class="row log-row"><span class="num muted">' + e.t + '</span><span class="lk l-kind">' + LOGWORD[e.kind] + '</span>' +
      '<span class="l-where clip">' + linkLine(e.line) + '</span><span class="l-text">' + esc(e.text) + '<span class="src"> · source: ' + e.src + '</span></span><span class="l-ref">' + refBtn(e.ref) + '</span></li>';
  }
  /* Fan-in. The page counts from the fixed members of the response group
     and from the replies. A reply counts when an admitted member sent it to
     the sender of the request, once, before the group closed. */
  function fanCount(owner, f) {
    var adm = f.members.filter(function (m) { return m.admitted; }), seen = {}, counted = 0, odd = [];
    f.replies.forEach(function (r) {
      var mem = adm.filter(function (m) { return m.id === r.from; })[0];
      if (r.re !== f.group) { odd.push([r, 'that does not name this request']); }
      else if (r.to !== owner) { odd.push([r, 'to the wrong destination']); }
      else if (r.afterClose) { odd.push([r, 'late']); }
      else if (!mem) { odd.push([r, 'from an agent that is not a member']); }
      else if (mem.cancelled) { odd.push([r, 'from a member whose request was cancelled']); }
      else if (seen[r.from]) { odd.push([r, 'duplicate']); }
      else { seen[r.from] = 1; counted++; }
    });
    return { admitted: adm.length, counted: counted, odd: odd, out: f.members.filter(function (m) { return !m.admitted; }), cancelled: adm.filter(function (m) { return m.cancelled; }),
      missing: adm.filter(function (m) { return m.id && !seen[m.id] && !m.cancelled; }).map(function (m) { return m.id; }), outside: adm.filter(function (m) { return m.outside; }).length };
  }
  function fanText(owner, f) {
    var c = fanCount(owner, f);
    return '<b>' + c.counted + ' of ' + c.admitted + ' replied</b>' +
      (c.cancelled.length ? ' · ' + c.cancelled.length + ' of ' + c.admitted + ' cancelled: ' + c.cancelled.map(function (m) { return m.id; }).join(', ') + ', still a member of the group' : '') +
      (c.out.length ? ' · ' + c.out.length + ' of ' + f.members.length + ' not admitted: ' + c.out.map(function (m) { return m.id + ', ' + esc(m.why); }).join('; ') : '') +
      (c.missing.length && f.state === 'open' ? ' · no reply yet from ' + c.missing.map(who).join(', ') : '') +
      (c.odd.length ? ' · not counted: ' + c.odd.map(function (o) { return 'a reply ' + o[1] + ' (' + o[0].id + ' from ' + o[0].from + ')'; }).join(', ') : '');
  }
  /* The separate words for waits: asked with no reply yet, registered wait, fan-in. */
  function waitRows(list, acts) {
    var out = [];
    list.forEach(function (s) {
      s.asked.forEach(function (a) { out.push({ since: a.since, h: '<li class="pair"><span class="kind">Asked, no reply yet</span><span>' + who(s.id) + ' asked ' + who(a.to) + ' for ' + txt(a, 'what') + '</span><span class="num muted">' + age(a.since) + '</span></li>' }); });
      s.regWaits.forEach(function (a) { out.push({ since: a.since, h: '<li class="pair"><span class="kind">Registered wait</span><span>' + who(s.id) + ' waits on ' + who(a.on) + ' for ' + txt(a, 'what') + (a.id ? ' <span class="muted mono">' + a.id + '</span>' : '') + (acts && a.id ? ' ' + actBtn('waitcancel', a.id, 'Cancel wait ' + a.id) : '') + '</span><span class="num muted">' + age(a.since) + '</span></li>' }); });
      s.fanin.forEach(function (f) {
        out.push({ since: f.since, h: '<li class="pair"><span class="kind">Fan-in · ' + f.state + '</span><span>' + who(s.id) + ' · ' + txt(f, 'what') + ' <span class="muted mono">' + f.group + '</span>: ' + fanText(s.id, f) + (f.note ? '<div class="src">' + esc(f.note) + '</div>' : '') + '</span><span class="num muted">' + age(f.since) + '</span></li>' });
      });
    });
    return out.sort(function (a, b) { return b.since - a.since; }).map(function (x) { return x.h; });
  }
  function msgRow(m) {
    var op = m.to === 'you' ? actBtn('ack', m.id) : isFinal(m) ? '<span class="muted">not in a queue: no cancel</span>' : actBtn('cancel', m.id, 'Cancel ' + m.id);
    return '<li class="msg"><span class="num muted">' + m.t + '</span><span><span class="mono muted">' + m.id + '</span> ' + who(m.from) + ' <span class="muted">to</span> ' + who(m.to) + ' <span class="muted">· ' + m.kind + (m.req ? ' to request ' + m.req : '') + (m.group ? ' · group ' + m.group : '') + '</span></span>' +
      '<span class="m-text">' + txt(m, 'text') + '</span><span class="m-state ' + (m.state === 'failed' ? 'red' : m.to === 'you' ? 'amber' : 'muted') + '">' + m.state + (m.lease ? ': ' + esc(m.lease) : '') +
      ' <span class="m-acts">' + actBtn('read', m.id, 'Read ' + m.id) + ' ' + op + '</span></span></li>';
  }
  function offNote(html) { return /data-act/.test(html) && !actionsOn() ? '<p class="off-note">' + offText() + '</p>' : ''; }
  /* The window with the least left, among readings that are current and valid. */
  function leastWindow() {
    var low = null;
    D.quota.forEach(function (q) { if (q.age >= 1440) { return; } q.windows.forEach(function (w) { if (w.bad || w.expired) { return; } if (!low || w.left < low.w.left) { low = { q: q, w: w }; } }); });
    return low;
  }
  /* Directed requests with no reply yet, of the whole plant, oldest first. */
  function unanswered() {
    var out = [];
    D.stations.forEach(function (s) { s.asked.forEach(function (a) { out.push({ from: s.id, to: a.to, since: a.since, id: a.id || '' }); }); });
    return out.sort(function (a, b) { return b.since - a.since || (a.from < b.from ? -1 : 1); });
  }

  /* ---------- plant ---------- */
  function plant() {
    var all = D.stations, c = count(all), total = all.length, h = '', bar = '', legend = '', ph = phone();
    ORDER.forEach(function (k) {
      if (panesFailed() && (k === 'needs' || k === 'finished')) { return; }
      if (c[k]) { bar += '<i class="seg-' + k + '" style="flex:' + c[k] + ' 1 0"></i>'; }
      legend += '<span' + (c[k] ? '' : ' class="zero"') + '>' + mk(k).replace('<i ', '<i aria-hidden="true" ') + '<b>' + c[k] + '</b> ' + (k === 'needs' ? (c[k] === 1 ? 'needs you' : 'need you') : k === 'working' && panesFailed() ? 'busy' : WORD[k]) + '</span>';
    });
    var items = needItems(), gates = items.filter(function (n) { return n.gate; });
    var wset = {}; items.forEach(function (n) { n.w.forEach(function (w) { wset[w.id] = 1; }); }); var behind = Object.keys(wset).length;
    var low = leastWindow(), qbad = failed('quota'), wbad = failed('windows');
    var hot = all.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), bd = bands();
    var T = D.totals['8 hours'], helpers = all.filter(function (s) { return s.countedHelper; }).length, overlap = all.filter(function (s) { return s.alsoIn.length; }).length;

    h += '<section class="band plant-top"><div class="now"><div class="census"><div class="head"><h1>Plant</h1><h2 class="plate">Agents by state</h2><span class="muted total">' +
      (censusBad ? '<b>no current total:</b> the counts do not add up' : total ? plural(total, 'agent') + ' online in ' + plural(D.lines.length, 'line') + (helpers ? '<span class="cov"> · ' + helpers + ' may be helpers</span>' : '') : 'no agent online') + '</span></div>';
    if (censusBad) {
      h += '<p class="note">The counts by state are not shown: the census failed its own check. The rows below are what the page read. Do not add them up.</p>';
    } else if (total) {
      h += '<div class="statebar" aria-hidden="true">' + bar + '</div><div class="legend">' + legend + '</div>';
      if (panesFailed()) { h += '<p class="note">Pane state is not readable since ' + D.observed.panes.at + ': each agent is shown as it reported itself, busy or idle.</p>'; }
    } else {
      h += '<p class="note">No agent is online. The last one stopped at ' + D.lastStop + '. Rows that need you and the activity of the shift are still below.</p>';
    }
    h += '</div>';
    h += '<a class="tile' + (items.length ? ' alarm' : '') + '" href="#needs"><span class="plate">Needs you</span><span class="big">' + items.length + '<small>' + (gates.length ? gates.length + ' for you to decide' : 'current') + '</small></span><span class="tp">' +
      (items.length ? plural(gates.length, 'question or decision', 'questions and decisions') + ' for you' + (behind ? ' · ' + plural(behind, 'agent') + ' waiting' : '') : 'nothing waits on you') + '</span></a>';
    /* Two figures that must not be mixed up: each one names what it measures. */
    h += '<a class="tile" href="#capacity"><span class="plate">Capacity</span>' +
      (low ? '<span class="big wide-only-b' + (low.w.left < 15 && !qbad ? ' amber' : '') + '">' + low.w.left + '%<small>left on ' + low.q.account + (qbad ? ', last good' : '') + '</small></span>' : '<span class="big muted wide-only-b">?<small>quota not known</small></span>') +
      '<span class="cap-line cap-q">' + (low ? 'Quota of ' + esc(low.q.account) + ', this window: <b class="num' + (low.w.left < 15 && !qbad ? ' amber' : '') + '">' + (100 - low.w.left) + '% used</b><span class="wide-only"> · ' + (qbad ? 'last good, ' : '') + 'read ' + age(low.q.age) + ' ago</span>' + (qbad ? '<span class="ph-only"> · last good</span>' : '') : 'Quota: no current reading') + '</span>' +
      '<span class="cap-line cap-c">' + (hot.length ? 'Context of ' + hot[0].id + ': <b class="num' + (wbad ? '' : ' red') + '">' + hot[0].ctx.pct + '% used</b>' + (wbad ? ' · last good' : '') + '<span class="wide-only">, ' + ctxAge(hot[0]) + (hot.length > 1 ? ' · ' + (hot.length - 1) + ' more' : '') + '</span>' : 'Context: no agent at 90% used or more') +
      (bd.unknown ? '<span class="wide-only"> · ' + bd.unknown + ' not known</span>' : '') + '</span></a>';
    h += '<a class="tile" href="#shift"><span class="plate">Shift activity</span><span class="big">' + (D.journal ? T.completed : '–') + '<small>' + (D.journal ? 'completed' : 'completed: not available') + '</small></span><span class="tp">from ' + D.shiftStart + ' to ' + D.now + ' · ' + (D.journal ? T.decided + ' decided · ' : '') + plural(T.turn, 'turn') + ' finished · ' + plural(T.reply, 'reply', 'replies') + ' · landings on trunk: not available</span></a>';
    h += '</div></section>';

    var cap = ph ? 2 : 4, st = standingCount(), gatesOut = items.slice(cap).filter(function (n) { return n.gate; });
    h += '<section class="band plant-need"><h2 class="plate">Needs you <b>' + items.length + ' current' + (gates.length ? '<span class="wide-only"> · ' + gates.length + ' for you to decide</span><span class="ph-only"> · ' + gates.length + ' to decide</span>' : '') + '</b>' + (items.length ? '<a class="more" href="#needs">All ' + items.length + '</a>' : '') + '</h2>';
    if (items.length) {
      h += '<ul class="rows plant-needs">' + items.slice(0, cap).map(needRow).join('') + '</ul>';
      if (gatesOut.length) {
        h += '<div class="gates-out"><span class="g-n">' + (ph ? 'Also for you to decide, not shown above (' + gatesOut.length + '):' : plural(gatesOut.length, 'more question or decision for you is', 'more questions and decisions for you are') + ' not shown above:') + '</span>' +
          gatesOut.map(function (n) { return '<a class="clip" href="#needs-' + n.id + '" data-key="' + esc(n.key) + '">' + esc(n.title) + '</a>'; }).join('') + '</div>';
      }
    } else { h += '<p class="quiet-line">Nothing needs you.</p>'; }
    if (items.length > cap || st) {
      h += '<p class="omitted">' + (items.length > cap ? '<a href="#needs">' + plural(items.length - cap, 'more current row is', 'more current rows are') + ' not shown' + (ph ? '' : ' here: open all ' + items.length) + '</a>' : '') +
        (items.length > cap && st ? ' · ' : '') + (st ? '<a href="#needs-standing">' + st + ' standing' + (ph ? '' : ' rows are folded') + '</a> <span class="muted wide-only">older than 24 hours with no waiter, or a stopped agent with no waiter</span>' : '') + '</p>';
    }
    h += '</section>';

    h += '<section class="band plant-lines"><h2 class="plate">Lines</h2>';
    if (!D.lines.length) { h += '<p class="quiet-line">No line has an agent online.</p>'; }
    else {
      h += '<div class="thead line-grid" aria-hidden="true"><span>Line</span><span>Agents</span><span>Now</span><span>Queue</span><span>Context at risk now</span><span>Last</span></div><ul class="rows line-rows">';
      var rowsL = D.lines.map(function (l) {
        var ls = ofLine(l.id), cc = count(ls), nr = D.needs.filter(function (n) { return n.line === l.id; }).length;
        return { l: l, st: ls, c: cc, nr: nr, score: (cc.needs + cc.stalled + nr) * 1000 + cc.working * 10 + ls.length };
      }).sort(function (a, b) { return b.score - a.score || (a.l.id < b.l.id ? -1 : 1); });
      /* A quiet line: every agent that is online is idle, none is at risk, nothing is in a queue, no row needs the owner. */
      rowsL.forEach(function (r) {
        var pendq = 0; r.st.forEach(function (s) { pendq += s.queue.pending; });
        r.quiet = r.c.idle === r.st.length && !pendq && !r.nr && !r.st.some(risk);
      });
      var quiet = rowsL.filter(function (r) { return r.quiet; });
      if (quiet.length < 3) { quiet = []; }
      rowsL.forEach(function (r) {
        if (quiet.indexOf(r) >= 0) { return; }
        var l = r.l, ls = sorted(r.st), off = D.offline[l.id] || 0, pend = 0, old = 0;
        ls.forEach(function (s) { pend += s.queue.pending; old = Math.max(old, s.queue.oldest); });
        var rk = ls.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), unk = ls.filter(function (s) { return !s.ctx.known; }).length, hist = ls.filter(historic).length;
        var last = ''; for (var i = 0; i < D.log.length; i++) { if (D.log[i].line === l.id) { last = D.log[i].t; break; } }
        h += '<li class="row line-grid line-row" data-line="' + esc(l.id) + '">' +
          '<span class="c-name"><a class="name" href="#line-' + l.id + '">' + esc(l.name) + '</a>' + (l.kind === 'project' ? '<span class="tag">project</span>' : '') + '</span>' +
          '<span class="c-marks">' + marks(ls, ph ? (off ? 7 : 10) : 28) + (off ? '<span class="muted off">' + (ls.length ? '+' : '') + off + ' offline</span>' : '') + '</span>' +
          '<span class="c-now counts">' + (ls.length ? '<b>' + ls.length + '</b> ' + (ls.length === 1 ? 'agent' : 'agents') + ': ' + summary(ls) : '<span class="muted">no agent online</span>') + '</span>' +
          '<span class="c-queue counts' + (pend ? '' : ' zero') + '">' + (pend ? '<b>' + pend + '</b> in queue · oldest ' + age(old) : '<span class="muted">none</span>') + '</span>' +
          '<span class="c-ctx counts' + (rk.length ? '' : ' zero') + '">' + (rk.length ? '<a class="mono" href="#station-' + rk[0].id + '">' + rk[0].id + '</a> <b' + (wbad ? '' : ' class="red"') + '>' + rk[0].ctx.pct + '% used</b> · ' + (wbad ? 'last good, ' : '') + age(rk[0].ctx.measured) + ' ago' + (rk.length > 1 ? ' · +' + (rk.length - 1) : '') : '<span class="muted">none</span>') +
            (unk ? '<span class="muted"> · ' + unk + ' not known</span>' : '') + (hist ? '<span class="muted"> · ' + hist + ' historic</span>' : '') + '</span>' +
          '<span class="c-last num muted">' + (last || '–') + '</span></li>';
      });
      h += '</ul>';
      if (quiet.length) {
        var qa = 0; quiet.forEach(function (r) { qa += r.st.length; });
        h += '<div class="quiet-lines"><h3 class="plate">Idle lines <b>' + quiet.length + ' lines · ' + plural(qa, 'agent') + ', all idle</b></h3><ul class="ql">' +
          quiet.sort(function (a, b) { return b.st.length - a.st.length; }).map(function (r) {
            return '<li class="qitem"><a class="name" href="#line-' + r.l.id + '">' + esc(r.l.name) + '</a>' + marks(r.st, ph ? 8 : 30) + '<span class="num muted">' + (r.st.length ? r.st.length + ' idle' : 'none online') + '</span></li>';
          }).join('') + '</ul></div>';
      }
      if (!censusBad && (overlap || helpers)) { h += '<p class="note census-note">' + (overlap ? plural(overlap, 'agent') + ' in two campaigns ' + (overlap === 1 ? 'is' : 'are') + ' counted once, in the campaign that was created later. ' : '') + (helpers ? '<b>' + plural(helpers, 'helper conversation') + ' are counted as agents.</b> The page cannot yet tell every helper from an agent, so the count may be too high by that many.' : '') + '</p>'; }
    }
    h += '</section>';

    /* The oldest directed requests with no reply yet, five at most. */
    var un = unanswered();
    if (un.length) {
      h += '<section class="band plant-pairs"><details class="fold" data-k="pairs"' + (ph ? '' : ' open') + '><summary><h2 class="plate">Unanswered requests <b>' + (un.length > 5 ? 'the 5 oldest of ' + un.length : un.length + ' open') + ' · oldest ' + age(un[0].since) + '</b></h2></summary><ul class="rows pairs">' +
        un.slice(0, 5).map(function (u) { return '<li class="pair"><span class="kind">Request, no reply yet</span><span>' + who(u.from) + ' <span class="arrow" aria-hidden="true">→</span><span class="vh"> asked </span> ' + who(u.to) + '</span><span class="num muted">' + age(u.since) + '</span></li>'; }).join('') +
        '</ul><p class="note">Directed requests of the whole plant that have no reply yet, oldest first. The link opens the sender. This is not the list of registered waits, and it is not what an agent holds. A request with no reply yet does not prove that the sender has stopped work.</p></details></section>';
    }

    /* At most three entries of the activity, and none on a phone. No prompt line here. */
    var SL = D.log.filter(function (e) { return e.t >= D.shiftStart && (D.journal || (e.kind !== 'completed' && e.kind !== 'decided')); });
    h += '<section class="band plant-activity"><h2 class="plate">Shift activity <b>newest 3</b><a class="more" href="#shift">All of the shift</a></h2>' +
      (SL.length ? '<ul class="rows">' + SL.slice(0, 3).map(logRow).join('') + '</ul>' : '<p class="quiet-line">Nothing happened in the last 8 hours.</p>') + '</section>';
    return h;
  }

  /* ---------- line ---------- */
  function lineScreen(id) {
    var l = line(id); if (!l) { return notFound('line ' + id); }
    var st = sorted(ofLine(l.id)), off = D.offline[l.id] || 0, h = '';
    var cur = st.filter(function (s) { return s.state === 'working' && s.work.text; }), lc = l.created ? ' · created ' + l.created : '', also = D.stations.filter(function (s) { return s.alsoIn.indexOf(l.id) >= 0; });
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / line</p><div class="head"><h1>' + esc(l.name) + '</h1>' +
      '<span class="tag">' + (l.kind === 'campaign' ? 'campaign' : l.kind === 'project' ? 'project, no campaign' : 'agents with no project') + '</span>' +
      '<span class="muted">' + plural(st.length, 'agent') + ' online' + (off ? ', ' + off + ' offline' : '') + (l.root ? ' · started ' + l.started + ' h ago' : '') + lc + '</span></div>' +
      (l.purpose ? '<p class="note strong">' + esc(l.purpose) + '</p>' : '') +
      '<p class="nowline">' + (cur.length ? '<span class="state">' + mk('working') + (panesFailed() ? 'Busy now' : 'Working now') + '</span> ' + who(cur[0].id) + ': ' + txt(cur[0].work, 'text') + (cur.length > 1 ? ' <span class="muted">· ' + (cur.length - 1) + ' more ' + (panesFailed() ? 'busy' : 'working') + '</span>' : '')
        : st.length ? '<span class="muted">No agent of this line works on a named task now.</span>' : '<span class="muted">No agent of this line is online.</span>') + '</p>' +
      (also.length ? '<p class="note">Also in this campaign, but counted in another line: ' + also.map(function (s) { return who(s.id) + ' (counted in ' + linkLine(s.line) + ', the campaign that was created later)'; }).join(', ') + '.</p>' : '') + '</section>';

    if (l.kind === 'campaign') {
      var f = l.flow, mine = l.gates.filter(function (g) { return g.owner === 'you'; }), rest = l.gates.filter(function (g) { return g.owner !== 'you'; });
      var gate = function (g) {
        return '<li class="gate"><span class="kind' + (g.owner === 'you' ? ' k-amber' : '') + '">' + g.kind + '</span><span>' + (g.need && findNeed(g.need) ? '<a href="#needs-' + g.need + '">' + esc(g.text) + '</a>' : esc(g.text)) + '</span><span class="muted num">' + (g.owner === 'you' ? '<b class="amber">waits for you</b> · open ' : who(g.owner) + ' · ') + (g.due || age(g.age)) + '</span></li>';
      };
      h += '<section class="band"><h2 class="plate">Gates <b>' + (l.gates.length ? l.gates.length + ' open · ' + (mine.length ? mine.length + (mine.length === 1 ? ' waits' : ' wait') + ' for you' : 'none waits for you') : 'none open') + '</b></h2>';
      if (l.gates.length) {
        h += '<ul class="rows gates">' + mine.map(gate).join('') + rest.slice(0, 3).map(gate).join('') + '</ul>';
        if (rest.length > 3) { h += '<details class="fold" data-k="gates-' + l.id + '"><summary>' + (rest.length - 3) + ' more open gates. None of them waits for you.</summary><ul class="rows gates">' + rest.slice(3).map(gate).join('') + '</ul></details>'; }
      } else { h += '<p class="quiet-line">No decision, question, hold or checkpoint is open.</p>'; }
      h += '<p class="words"><b>Assignments by status:</b> ' + f.planned + ' planned · ' + f.dispatched + ' dispatched · ' + f.in_progress + ' in progress · ' + f.review + ' in review · ' + f.completed + ' completed</p></section>';
    } else {
      h += '<section class="band"><p class="note">' + (l.kind === 'project' ? 'These agents work in the project ' + esc(l.name) + ' and are in no campaign.' : 'These agents are in no campaign and name no project.') + ' The page has no assignments, gates or roles for them, so this screen shows the agents and their deliveries only.</p></section>';
    }

    h += '<section class="band"><h2 class="plate">Agents <b>' + (st.length ? summary(st) : 'none online') + '</b></h2>';
    if (st.length) {
      h += '<div class="thead st-grid" aria-hidden="true"><span>State</span><span>Agent</span><span>Works on</span><span>Holds and queue</span><span>Asked and waits</span><span>Context · mark at 90%</span></div><ul class="rows">' + st.map(stationRow).join('') + '</ul>';
    } else { h += '<p class="quiet-line">No agent of this line is online.</p>'; }
    if (off) { h += '<p class="note">' + plural(off, 'agent') + ' of this line ' + (off === 1 ? 'is' : 'are') + ' not online. An agent that is not online has no screen in this prototype.</p>'; }
    h += '</section>';

    var ws = waitRows(st), ms = D.messages.filter(function (m) { return m.line === l.id; }), mh = ms.map(msgRow).join('');
    h += '<section class="band"><h2 class="plate">Requests and waits <b>' + (ws.length ? ws.length + ' open' : 'none open') + '</b></h2>' +
      (ws.length ? '<ul class="rows">' + ws.join('') + '</ul><p class="note">The page keeps these apart: what an agent holds, how long a delivery is in a queue, a request with no reply yet, and a registered wait. A request with no reply yet does not prove that the sender has stopped work.</p>' : '<p class="quiet-line">No agent of this line has asked with no reply yet, and none has a registered wait.</p>') + '</section>';
    h += '<section class="band"><h2 class="plate">Deliveries <b>newest first</b></h2>' + (ms.length ? '<ul class="rows">' + mh + '</ul>' + offNote(mh) : '<p class="quiet-line">No delivery in the last 8 hours.</p>') + '</section>';
    return h;
  }
  function stationRow(s) {
    var holds = [], w = [];
    if (s.holds.length) { holds.push('holds ' + plural(s.holds.length, 'request') + ' · ' + age(s.holds[0].age)); }
    if (s.queue.pending) { holds.push('<b class="num">' + s.queue.pending + '</b> in its queue · oldest ' + age(s.queue.oldest)); }
    s.asked.forEach(function (a) { w.push('asked ' + who(a.to) + ' · no reply yet · ' + age(a.since)); });
    s.regWaits.forEach(function (a) { w.push('registered wait on ' + who(a.on) + ' · ' + age(a.since)); });
    s.fanin.forEach(function (f) { var fc = fanCount(s.id, f); w.push('fan-in: ' + fc.counted + ' of ' + fc.admitted + ' replied' + (f.state !== 'open' ? ' · ' + f.state : '')); });
    return '<li class="row st-grid st-row">' +
      '<span class="c-state state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + ' <span class="muted num">' + age(s.since) + '</span></span>' +
      '<span class="c-agent"><a class="label" href="#station-' + s.id + '">' + s.id + '</a>' + (s.role ? '<div class="role">' + esc(s.role) + '</div>' : '') +
        (s.alsoIn.length ? '<div class="role">also in ' + s.alsoIn.map(lname).join(', ') + '</div>' : '') + (s.helpers.length ? '<div class="role">+ ' + plural(s.helpers.length, 'helper conversation') + '</div>' : '') + (s.countedHelper ? '<div class="role">may be a helper conversation</div>' : '') + '</span>' +
      '<span class="c-work">' + (s.work.text ? esc(s.work.text) + '<div class="src">' + SRC[s.work.src] + '</div>' : s.work.withheld ? HELD : '<span class="muted">nothing reported</span>') + '</span>' +
      '<span class="c-holds counts">' + holds.join('<br>') + '</span>' +
      '<span class="c-waits counts">' + w.join('<br>') + '</span>' +
      '<span class="c-ctx">' + ctxCell(s) + '</span></li>';
  }

  /* ---------- station ---------- */
  function stationScreen(id) {
    var s = station(id); if (!s) { return notFound(id + ' is not online'); }
    var l = line(s.line), h = '', onIt = [];
    D.stations.forEach(function (x) {
      x.asked.forEach(function (a) { if (a.to === id) { onIt.push('<li class="pair"><span class="kind">Asked, no reply yet</span><span>' + who(x.id) + ' asked for ' + esc(a.what) + '</span><span class="num muted">' + age(a.since) + '</span></li>'); } });
      x.regWaits.forEach(function (a) { if (a.on === id) { onIt.push('<li class="pair"><span class="kind">Registered wait</span><span>' + who(x.id) + ' waits for ' + esc(a.what) + '</span><span class="num muted">' + age(a.since) + '</span></li>'); } });
    });
    var ms = D.messages.filter(function (m) { return m.from === id || m.to === id; }), mh = ms.map(msgRow).join(''), own = waitRows([s], true);
    var toYou = ms.filter(function (m) { return m.from === id && m.to === 'you'; })[0];
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / ' + linkLine(s.line) + ' / agent</p><div class="head"><h1 class="mono">' + s.id + '</h1>' +
      '<span class="state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + ' for ' + age(s.since) + '</span>' + (s.role ? '<span class="muted">' + esc(s.role) + '</span>' : '') + '</div>' +
      (s.selfReported ? '<p class="note">Pane state is not readable since ' + D.observed.panes.at + '. This state is what the agent reported itself.</p>' : '') +
      (s.countedHelper ? '<p class="note">This session may be a helper conversation of another agent. The page counts it as an agent until it can tell.</p>' : '') + '</section>';
    h += '<section class="band two"><div>';
    h += '<div class="block"><h2 class="plate">Works on</h2>' + (s.work.text ? '<p class="worktext">' + esc(s.work.text) + '</p><p class="note">' + SRC[s.work.src] + (s.tracker ? ' · ' + refBtn(s.tracker) : '') + '</p>'
      : s.work.withheld ? '<p class="quiet-line">' + HELD + ' The page shows no part of it.</p>' : '<p class="quiet-line">Nothing reported. The agent gave no task text, holds no request, has sent no message, and no prompt line can be read for its harness.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Holds <b>what it has taken and not finished</b></h2>' + (s.holds.length ? '<ul class="rows">' + s.holds.map(function (x) { return '<li class="gate"><span class="kind">Request</span><span>' + esc(x.what) + '</span><span class="num muted">held for ' + age(x.age) + '</span></li>'; }).join('') + '</ul>' : '<p class="quiet-line">It holds nothing.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Queue <b>deliveries it has not taken</b></h2>' + (s.queue.pending ? '<p class="quiet-line"><b class="num">' + s.queue.pending + '</b> ' + (s.queue.pending === 1 ? 'delivery is' : 'deliveries are') + ' in its queue. The oldest has been there for ' + age(s.queue.oldest) + '.</p>' : '<p class="quiet-line">Its queue is empty.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Requests and waits</h2>' +
      (own.length ? '<p class="sublabel">Its own</p><ul class="rows">' + own.join('') + '</ul>' : '') +
      (onIt.length ? '<p class="sublabel">On this agent</p><ul class="rows">' + onIt.join('') + '</ul>' : '') +
      (!own.length && !onIt.length ? '<p class="quiet-line">It has asked nothing that has no reply yet, it has no registered wait, and no agent waits on it.</p>' : '') + '</div>';
    if (s.helpers.length) { h += '<div class="block"><h2 class="plate">Helper conversations <b>' + s.helpers.length + ', not counted as agents</b></h2><ul class="rows">' + s.helpers.map(function (x) { return '<li class="gate"><span class="kind">' + esc(x.name) + '</span><span class="muted">' + esc(x.state) + '</span><span></span></li>'; }).join('') + '</ul><p class="note">The page shows the name and the state of a helper conversation. It does not show its task text.</p></div>'; }
    h += '<div class="block"><h2 class="plate">Deliveries</h2>' + (ms.length ? '<ul class="rows">' + mh + '</ul>' + offNote(mh) : '<p class="quiet-line">No delivery in the last 8 hours.</p>') + '</div>';
    h += '</div><div>';
    h += '<div class="block"><h2 class="plate">Context</h2>';
    if (s.ctx.known) {
      var hot = risk(s) && !failed('windows');
      h += '<span class="big' + (hot ? ' red' : '') + '">' + s.ctx.pct + '%<small>of its context window is used</small></span><div class="gauge' + (hot ? ' hot' : '') + (failed('windows') ? ' unk' : '') + '" aria-hidden="true">' + (failed('windows') ? '' : '<i style="width:' + s.ctx.pct + '%"></i>') + '</div>' +
        '<p class="note">' + s.ctx.used + ' thousand of ' + (s.ctx.window >= 1000 ? '1 million' : s.ctx.window + ' thousand') + ' tokens · ' + (100 - s.ctx.pct) + '% left · ' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + ' · ' + ctxAge(s) + '. The mark on the bar is at 90% used.' + (failed('windows') ? ' This is the last good reading, not a fresh one, so the bar is not filled.' : '') + (historic(s) ? ' This measurement is historic: older than 24 hours. It is not counted as a risk now.' : '') + '</p>';
    } else { h += '<span class="big muted">?<small>not known</small></span><p class="note">' + esc(s.ctx.reason) + '.</p>'; }
    h += '</div>';
    var acts = [actBtn('write', s.id, 'Write to ' + s.id, true)];
    if (toYou) { acts.push(actBtn('ack', toYou.id)); if (toYou.kind === 'request') { acts.push(actBtn('reply', s.id, 'Reply to its request')); } }
    h += '<div class="block"><h2 class="plate">Agent</h2><dl class="kv"><dt>Line</dt><dd>' + linkLine(s.line) + (l && l.kind !== 'campaign' ? ' (no campaign)' : '') + '</dd>' +
      (s.alsoIn.length ? '<dt>Also in</dt><dd>' + s.alsoIn.map(linkLine).join(', ') + ' (counted once, in ' + esc(lname(s.line)) + ': that campaign was created later. A role edit does not change this.)</dd>' : '') +
      (s.role ? '<dt>Role</dt><dd>' + esc(s.role) + '</dd>' : '') + '<dt>Harness</dt><dd>' + s.harness + ' · ' + s.model + '</dd><dt>Subscription</dt><dd>' + (s.account ? '<a href="#capacity">' + s.account + '</a>' : 'not known') + '</dd>' +
      '<dt>Pane</dt><dd>' + (panesFailed() ? esc(pane(s)) + ' <span class="muted">(last known)</span>' : esc(pane(s))) + '</dd><dt>Online for</dt><dd>' + s.started + ' h</dd></dl>' + actions(acts) + '</div>';
    h += '</div></section>';
    return h;
  }

  /* ---------- needs you ---------- */
  function needsScreen() {
    var items = needItems(), h = '', st = standingCount(), answers = items.filter(function (n) { return n.gate; }).length;
    h += '<section class="band"><div class="head"><h1>' + (items.length ? items.length + (items.length === 1 ? ' row needs you' : ' rows need you') : 'Nothing needs you') + '</h1><span class="muted">' +
      (items.length ? plural(answers, 'question or decision', 'questions and decisions') + ' for you come first. Then the rows with the most agents waiting, and the newest first among equals.' : 'A row appears here when an agent asks you something, waits for your turn, or stops.') + '</span></div>' +
      (panesFailed() ? '<p class="note"><b class="amber">Rows of the type "Your turn" are missing.</b> Pane state is not readable since ' + D.observed.panes.at + ', so the page cannot tell which agents wait for you in a pane.</p>' : '') + '</section>';
    h += '<section class="band split"><div class="need-list">';
    [['Questions and decisions for you', 'open until they are settled, expired or given to another person', function (n) { return n.gate; }],
      ['Other rows', 'the most agents waiting first, then the newest', function (n) { return !n.gate; }]].forEach(function (g) {
      var rows = items.filter(g[2]);
      if (!rows.length) { return; }
      h += '<h2 class="group-h">' + g[0] + ' <b class="num">' + rows.length + '</b><span>' + g[1] + '</span></h2><ul class="rows">' + rows.map(needRow).join('') + '</ul>';
    });
    if (st) {
      h += '<details class="fold standing" id="standing" data-k="standing"' + (selNeed === 'standing' ? ' open' : '') + '><summary><b class="num">' + st + '</b> standing rows: older than 24 hours with no waiter, or a stopped agent with no waiter</summary>' +
        '<p class="note">They are not counted above and they raise no colour. An open question or decision for you is never folded here, however old it is.</p>' +
        D.standing.map(function (g) {
          return '<h3 class="group-h">' + esc(g.cause) + ' <b class="num">' + g.count + '</b><span>oldest ' + g.oldest + '</span></h3><ul class="rows">' + g.rows.map(function (r) { return '<li class="gate"><span class="mono">' + r[0] + '</span><span>' + esc(r[2]) + '</span><span class="muted">' + r[1] + '</span></li>'; }).join('') +
            (g.count > g.rows.length ? '<li class="gate"><span></span><span class="muted">and ' + (g.count - g.rows.length) + ' more of this kind. The prototype lists ' + g.rows.length + '.</span><span></span></li>' : '') + '</ul>';
        }).join('') + '</details>';
    }
    h += '</div><aside class="detail" id="detail" aria-labelledby="detail-h">' + detail(selNeed && selNeed !== 'standing' ? findNeed(selNeed) : null) + '</aside></section>';
    return h;
  }

  /* ---------- capacity ---------- */
  function capacity() {
    var h = '', all = D.stations, qbad = failed('quota'), wbad = failed('windows'), bd = bands(), sub = bySubscription(), low = leastWindow();
    var hot = all.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), hist = all.filter(historic), unk = all.filter(function (s) { return !s.ctx.known; });
    h += '<section class="band"><div class="head"><h1>Capacity</h1><span class="muted">Context of the agents, quota of the subscriptions, tokens.</span></div></section>';

    h += '<section class="band"><h2 class="plate">' + (wbad ? 'Context: last good readings' : 'Context at risk now') + ' <b>' + (!all.length ? 'no agent online' : wbad ? plural(hot.length, 'agent') + ' at 90% used or more when the reader last worked' : plural(hot.length, 'agent') + ' at 90% used or more, by a fresh measurement') + '</b></h2>';
    if (failed('windows')) { h += '<p class="note"><b class="amber">The reader of context failed at ' + D.observed.windows.at + '.</b> The figures are the last good ones. A new risk cannot be seen until the reader is back.</p>'; }
    if (hot.length) {
      h += '<ul class="rows">' + hot.map(function (s) {
        return '<li class="row hot-row"><a class="mono strong" href="#station-' + s.id + '">' + s.id + '</a><span>Context: <b class="' + (wbad ? '' : 'red ') + 'num">' + s.ctx.pct + '% used</b> · ' + (100 - s.ctx.pct) + '% left</span><span>' + ctxAge(s) + '</span><span class="muted">' + linkLine(s.line) + ' · ' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + '</span><span class="state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + '</span></li>';
      }).join('') + '</ul>';
    } else if (all.length) { h += '<p class="quiet-line">No agent is at 90% or more by a measurement of the last 24 hours.</p>'; }
    else { h += '<p class="quiet-line">No agent is online, so there is no context to show.</p>'; }
    h += '</section>';

    /* One scoped usage figure, in the first view also on a phone. */
    h += '<section class="band"><h2 class="plate">Quota: the window with the least left <b>' + (qbad ? 'last good reading' : 'of ' + plural(D.quota.length, 'subscription')) + '</b></h2>' +
      (low ? '<p class="least-row">Quota of <span class="acct">' + esc(low.q.account) + '</span>: <b class="num">' + (100 - low.w.left) + '% used of the allowance of this window</b> · <span class="num' + (low.w.left < 15 && !qbad ? ' amber' : '') + '">' + low.w.left + '% left</span> · ' +
        (low.w.name ? 'window: ' + esc(low.w.name.toLowerCase()) : 'a window with no name') + ' · read ' + age(low.q.age) + ' ago' + (qbad ? ' · last good reading, the reader failed at ' + D.observed.quota.at : '') + '</p>'
        : '<p class="least-row muted">No current and valid quota reading.</p>') + '</section>';

    if (all.length) {
      var max = Math.max.apply(null, bd.b.concat([1]));
      h += '<section class="band"><h2 class="plate">' + (wbad ? 'Context of all agents: last good readings' : 'Context of all agents') + ' <b>' + (all.length - bd.historic - bd.unknown) + (wbad ? ' last known · ' : ' fresh · ') + bd.historic + ' historic · ' + bd.unknown + ' not known</b></h2><ul class="rows">' +
        BANDS.map(function (x, i) { return '<li class="band-row"><span>' + x[0] + ' used</span><span class="q-bar' + (i === 3 && bd.b[i] && !wbad ? ' hotbar' : '') + (wbad ? ' unk' : '') + '" aria-hidden="true">' + (wbad ? '' : '<i style="width:' + Math.round(100 * bd.b[i] / max) + '%"></i>') + '</span><span class="num"><b>' + bd.b[i] + '</b> ' + (bd.b[i] === 1 ? 'agent' : 'agents') + '</span></li>'; }).join('') +
        '<li class="band-row apart"><span>Historic: measured more than 24 hours ago</span><span class="muted">' + (hist.length ? hist.slice(0, 4).map(function (s) { return who(s.id) + ' ' + s.ctx.pct + '% used, ' + age(s.ctx.measured) + ' ago'; }).join(' · ') + (hist.length > 4 ? ' · and ' + (hist.length - 4) + ' more' : '') : '') + '</span><span class="num"><b>' + bd.historic + '</b> ' + (bd.historic === 1 ? 'agent' : 'agents') + '</span></li>' +
        '<li class="band-row apart"><span>Not known</span><span class="muted">' + (unk.length ? 'No record that the reader can read. They are not counted as fine.' : '') + '</span><span class="num"><b>' + bd.unknown + '</b> ' + (bd.unknown === 1 ? 'agent' : 'agents') + '</span></li></ul>' +
        '<p class="note">Counts of agents by the share of their context window that is used. ' + (wbad ? 'The reader failed at ' + D.observed.windows.at + ': the bands hold the last good measurements, which are not fresh, and no bar is drawn.' : 'The bands hold fresh measurements only.') + ' Together with historic and not known they give ' + all.length + ', the number of agents online.</p></section>';
    }

    h += '<section class="band"><h2 class="plate">Quota of each subscription <b>' + (qbad ? 'last good reading, reader failed at ' + D.observed.quota.at + ' (' + reasonWord('quota') + ')' : 'read ' + secs(D.observed.quota.age) + ' ago') + '</b></h2>';
    if (qbad) { h += '<p class="note"><b>The reader of quota failed at ' + D.observed.quota.at + '.</b> Each row shows its last good reading with its age, and no row is marked as low. The token count below has its own reader and is not affected.</p>'; }
    h += '<p class="note">Percent used and percent left are shares of the allowance of that window. The mark on a bar is at 85% used. The share of time that has passed is a different figure and is given in words.</p><ul class="rows">';
    D.quota.forEach(function (q) {
      var n = sub.rows.filter(function (r) { return r.account === q.account; })[0].n, old = q.age >= 1440;
      h += '<li class="q-row"><span><span class="acct">' + q.account + '</span><div class="src">' + q.harness + ' · ' + plural(n, 'agent') + ' online</div></span><span class="q-wins">';
      q.windows.forEach(function (w) {
        var wn = '<span>' + (w.name ? 'Window: ' + esc(w.name.toLowerCase()) : 'A window with no name') + '<div class="src">applies to: ' + esc(w.applies) + '</div></span>';
        if (w.bad || w.expired) {
          h += '<div class="q-win">' + wn + '<span class="q-bar unk" aria-hidden="true"></span><span class="muted"><b>not known</b><div class="src">' + (w.bad ? 'the service gave a percentage outside 0 to 100' : 'not a current reading: ' + esc(w.expired)) + '</div></span></div>';
          return;
        }
        var used = 100 - w.left, lowq = w.left < 15 && !old && !qbad, dim = old || qbad;
        h += '<div class="q-win">' + wn +
          '<span class="q-bar' + (lowq ? ' low' : '') + (dim ? ' unk' : ' lim') + '" aria-hidden="true">' + (dim ? '' : '<i style="width:' + used + '%"></i>') + '</span>' +
          '<span' + (dim ? ' class="muted"' : '') + '><b class="num">' + used + '% used</b> · <b class="num' + (lowq ? ' amber' : '') + '">' + w.left + '% left</b><div class="src">resets ' + w.resets + (w.elapsed !== null ? ' · time: ' + w.elapsed + '% of the window has passed' : ' · the service gives no length for this window') + '</div></span></div>';
      });
      h += '</span><span class="q-age' + (old ? ' amber' : ' muted') + '">' + (old ? '<b>historic:</b> read ' + age(q.age) + ' ago' : 'read ' + age(q.age) + ' ago' + (qbad ? ', last good' : '')) + '</span></li>';
    });
    sub.rows.filter(function (r) { return r.noReading; }).forEach(function (r) {
      h += '<li class="q-row"><span><span class="acct">' + esc(r.account) + '</span><div class="src">' + esc(r.harness) + ' · ' + plural(r.n, 'agent') + ' online</div></span><span class="q-wins muted">The binding of these agents to this subscription is known. The service gave no reading for it.</span><span class="q-age muted">no reading</span></li>';
    });
    h += '<li class="q-row"><span><span class="acct">Subscription not known</span><div class="src">' + plural(sub.unknown, 'agent') + ' online</div></span><span class="q-wins muted">No quota can be shown for an agent whose subscription the page does not know.</span><span class="q-age muted">no reading</span></li></ul>' +
      '<p class="note">The agents of all rows together are ' + all.length + ', the number of agents online. A window with no name is a valid reading: the page shows it and does not guess its length. The page shows no price: pricing is not available here.</p></section>';

    var T = D.tokens, tbad = failed('tokens');
    h += '<section class="band"><h2 class="plate">Tokens <b>' + (tbad ? 'last good reading, reader failed at ' + D.observed.tokens.at + ' (' + reasonWord('tokens') + ')' : 'read ' + secs(D.observed.tokens.age) + ' ago') + '</b></h2>' +
      '<p class="tokens"><span class="big">' + T.total + '<small>' + T.unit + '</small></span></p>' +
      '<dl class="kv wide"><dt>Counts</dt><dd>' + T.scope + '</dd><dt>Period</dt><dd>' + T.period + '. ' + T.bucket + '</dd><dt>How exact</dt><dd>' + T.fidelity + '</dd><dt>Age</dt><dd>' + (tbad ? 'last good reading, ' + secs(D.observed.tokens.age) + ' old.' : 'read ' + secs(D.observed.tokens.age) + ' ago.') + ' This reading is separate from the quota reading.</dd></dl>' +
      actions([actBtn('usage', '', 'Open the usage page')]) + '</section>';
    return h;
  }

  /* ---------- shift activity ---------- */
  function shiftScreen() {
    var h = '', T = D.totals[shift], kinds = [['all', 'All']].concat(window.SFU.kinds.map(function (k) { return [k, LOGWORD[k]]; }));
    var J = D.journal, part = shift === '7 days', dated = { completed: 1, decided: 1 };
    var L = (D.periodStart[shift] ? D.log.filter(function (e) { return e.t >= D.periodStart[shift]; }) : D.log).filter(function (e) { return (logKind === 'all' || e.kind === logKind) && (J || !dated[e.kind]); });
    var noJ = J ? 0 : T.completed + T.decided, whole = logKind === 'all' ? T.all - noJ : (!J && dated[logKind] ? 0 : T[logKind]), shown = L.slice(0, D.logCap);
    function jt(k, word) { return '<div data-tally="' + k + '"><dt>' + word + '</dt><dd' + (J && !part ? '>' + T[k] : ' class="na">not available' + (J ? ' for all 7 days' : '')) + '</dd></div>'; }
    h += '<section class="band"><div class="head"><h1>Shift activity</h1><span class="muted">the last</span><span class="chips" role="group" aria-label="Period">' + ['4 hours', '8 hours', '24 hours', '7 days'].map(function (s) { return '<button type="button" class="chip" data-k="shift-' + s + '" data-shift="' + s + '" aria-pressed="' + (s === shift) + '">' + s + '</button>'; }).join('') + '</span></div>' +
      '<h2 class="plate">Totals of the whole period <b>' + (D.periodStart[shift] ? 'from ' + D.periodStart[shift] + ' to ' + D.now + ' · ' : '') + 'counted apart from the list below</b></h2>' +
      '<dl class="tally"><div data-tally="turn"><dt>turns finished</dt><dd>' + T.turn + '</dd></div>' + jt('decided', 'decisions settled') + jt('completed', 'assignments completed') +
      '<div data-tally="landing"><dt>verified landings</dt><dd class="na">not available</dd></div><div><dt>replies</dt><dd>' + T.reply + '</dd></div><div><dt>started</dt><dd>' + T.started + '</dd></div><div><dt>stopped</dt><dd>' + T.stopped + '</dd></div></dl>' +
      '<p class="note">These four are different things and are counted apart. A finished turn is one turn of an agent: an assignment takes many turns. A decision is settled by a person or a root. An assignment is completed when the ledger records it. A landing is verified when the landing tool reports the push to trunk.</p>' +
      (J ? '<p class="note">Completed and decided take their time from ' + J.name + ', which starts on ' + J.from + '. The time of the first request and the last change of a ledger row cannot date them. Completed does not mean merged or landed on trunk, and a report by an agent alone is not counted.</p>'
        : '<p class="note"><b>Completed and decided: not available.</b> They need a dated record of each transition: the transition journal of the ledger, which does not exist yet. The time of the first request and the last change of a ledger row cannot date them. The page counts them from the first day of the journal.</p>') +
      '<p class="note"><b>Landed on trunk: not available.</b> The page has no evidence of landings. Evidence from the landing tool needs an owner decision.</p>' +
      (J ? '<p class="note"><b>Decided: not available before ' + J.from + '.</b> The journal starts on that day' + (part ? ', and these 7 days start on 26 February. So the page gives no total for all 7 days. Since ' + J.from + ': ' + T.completed + ' completed, ' + T.decided + ' decided.' : '.') + '</p>' : '') + '</section>';
    h += '<section class="band"><h2 class="plate">Entries <b>' + (whole ? 'newest ' + shown.length + ' of ' + whole : 'none') + '</b></h2><div class="chips" role="group" aria-label="Type of entry">' + kinds.map(function (k) { return '<button type="button" class="chip" data-k="kind-' + k[0] + '" data-kind="' + k[0] + '" aria-pressed="' + (k[0] === logKind) + '">' + k[1] + ' <span class="num">' + (k[0] === 'all' ? T.all - noJ : !J && dated[k[0]] ? 'n/a' : T[k[0]]) + '</span></button>'; }).join('') + '</div>';
    h += shown.length ? '<ul class="rows log-list">' + shown.map(logRow).join('') + '</ul>' + (whole > shown.length ? '<p class="note">The list shows the newest ' + shown.length + ' of ' + whole + ' entries. The totals count all ' + whole + '.' + (shift === '7 days' ? ' The prototype has entries for one day only.' : '') + '</p>' : '')
      : '<p class="quiet-line">' + (T.all ? 'No entry of this type in this period.' : 'Nothing happened in this period. An entry appears when an assignment is completed, a decision is settled, a request gets its reply, or an agent starts or stops.') + '</p>';
    h += '<p class="note">Every entry takes its time from one dated source: the time of an event, the start or end of a session, or the transition journal of the ledger. Where no dated source exists, the page says "not available". One event gives one entry, also when the page reads it twice.</p></section>';
    return h;
  }

  function notFound(what) { return '<section class="band"><h1>Not here: ' + esc(what) + '</h1><p class="note">It may have stopped, or the address is wrong. <a href="#plant">Back to the plant</a></p></section>'; }

  /* ---------- frame ---------- */
  function route() {
    var h = (location.hash || '#plant').slice(1);
    try { h = decodeURIComponent(h); } catch (e) { /* keep the raw fragment */ }
    if (h.indexOf('line-') === 0) { return ['line', h.slice(5)]; }
    if (h.indexOf('station-') === 0) { return ['station', h.slice(8)]; }
    if (h.indexOf('needs-') === 0) { return ['needs', h.slice(6)]; }
    if (h === 'log') { h = 'shift'; }
    if (['plant', 'needs', 'capacity', 'shift'].indexOf(h) < 0) { h = 'plant'; }
    return [h, null];
  }
  function frame(screen) {
    var n = needItems().length, cur = (screen === 'line' || screen === 'station') ? 'plant' : screen;
    var tabs = [['plant', 'Plant', '▦'], ['needs', 'Needs you', '◆'], ['capacity', 'Capacity', '▥'], ['shift', 'Shift activity', '≡']];
    function badge() { return '<span class="badge' + (n ? ' on' : '') + '">' + n + '</span>'; }
    $('tabs-top').innerHTML = tabs.map(function (t) { return '<a href="#' + t[0] + '"' + (t[0] === cur ? ' aria-current="page"' : '') + '>' + t[1] + (t[0] === 'needs' ? badge() : '') + '</a>'; }).join('');
    $('tabs-bottom').innerHTML = tabs.map(function (t) { return '<a href="#' + t[0] + '"' + (t[0] === cur ? ' aria-current="page"' : '') + '><span class="ico" aria-hidden="true">' + (t[0] === 'needs' ? '' : t[2]) + '</span>' + (t[0] === 'needs' ? badge() : '') + '<span>' + t[1] + '</span></a>'; }).join('');
    var f = $('fresh'), o = D.observed, b = '', bad = window.SFU.sources.filter(failed), why = snapWhy();
    var NAMES = { store: 'Agents, queues and deliveries', panes: 'Pane state', windows: 'Context of the agents', quota: 'Quota', tokens: 'Tokens' }, SHORT = { store: 'store', panes: 'pane state', windows: 'context', quota: 'quota', tokens: 'tokens' };
    function src(k) { var x = o[k]; return '<dt>' + NAMES[k] + '</dt><dd data-src="' + k + '" data-status="' + x.status + '"' + (x.status !== 'ok' ? ' class="bad"' : '') + '>' + (x.status === 'ok' ? 'read ' + secs(x.age) + ' ago' : (x.status === 'lost' ? 'last read at ' + x.at : 'failed at ' + x.at + ' (' + reasonWord(k) + ')') + ' · last good reading is ' + secs(x.age) + ' old') + '</dd>'; }
    $('sources').innerHTML = '<h2 class="plate">What the page reads</h2><dl>' + window.SFU.sources.map(src).join('') + '</dl><p class="note">Each source has its own age. One failed source does not hide the others, and one source that comes back does not clear another.</p>';
    var txt, badTxt = bad.length ? '<span class="src-bad" data-bad="' + bad.join(' ') + '"><b>' + plural(bad.length, 'source') + ' not readable:</b> ' + bad.map(function (k) { return SHORT[k] + ' since ' + o[k].at; }).join(', ') + '.' + (panesFailed() ? ' <a href="#needs">What is missing</a>' : '') + '</span>' : '';
    if (why) {
      f.className = 'fresh warn'; txt = D.live.connected ? 'Actions off' + (bad.length ? ' · ' + bad.length + ' failed' : '') : 'Not live · last read ' + o.store.at;
      b = '<div class="banner">' + (D.live.connected ? '<strong>Actions with an effect are off: ' + why + '.</strong> <span>You can browse. They come back with the first fresh snapshot.</span>'
        : '<strong>Not live since ' + o.store.at + '.</strong> <span>You can browse the last known state. Actions with an effect are off. They come back with the first fresh snapshot.</span> <button type="button" class="ghost" id="fresh-snap">Prototype: let the first fresh snapshot arrive</button>') + badTxt + '</div>';
    } else if (bad.length) {
      f.className = 'fresh warn'; txt = 'Live in part · ' + bad.length + ' failed';
      b = '<div class="banner quiet">' + badTxt + '<span>The rest is live.</span></div>';
    } else { f.className = 'fresh'; txt = 'Live · read ' + o.store.age + ' s ago'; }
    /* Write the strip and the banner only when their text changes. */
    if (f.getAttribute('data-t') !== txt) { f.setAttribute('data-t', txt); f.innerHTML = '<span class="lamp" aria-hidden="true"></span><span>' + txt + '</span>'; }
    if ($('banner').getAttribute('data-t') !== b) { $('banner').setAttribute('data-t', b); $('banner').innerHTML = b; }
    document.body.classList.toggle('stale-data', !D.live.connected);
  }
  var TITLES = { plant: 'Plant', needs: 'Needs you', capacity: 'Capacity', shift: 'Shift activity' };
  function render(keep) {
    var r = route(), main = $('main'), ae = document.activeElement, key = ae && main.contains(ae) ? keyOf(ae) : null, y = window.scrollY, open = [];
    Array.prototype.forEach.call(main.querySelectorAll('details[open][data-k]'), function (d) { open.push(d.getAttribute('data-k')); });
    if (r[0] === 'needs') { if (r[1]) { selNeed = r[1]; } } else { selNeed = null; }
    /* The scope of the route that is open. A snapshot of another scope does not count. */
    D.live.scope = r[0] === 'line' ? 'line:' + (line(r[1]) ? line(r[1]).id : r[1]) : r[0] === 'station' ? 'station:' + r[1] : r[0];
    if (D.live.snapshot && D.live.snapshot.auto) { D.live.snapshot.scope = D.live.scope; }
    /* A directed request is answered only by a reply that names it and that its recipient sent to its sender. */
    D.stations.forEach(function (s) { if (s.asked.length) { s.asked = s.asked.filter(function (a) { return !(a.id && D.messages.some(function (m) { return m.kind === 'reply' && m.req === a.id && m.from === a.to && m.to === s.id; })); }); } });
    var cres = censusCompute(); censusBad = !cres.ok;
    frame(r[0]);
    main.setAttribute('data-screen', r[0]);
    main.innerHTML = r[0] === 'plant' ? plant() : r[0] === 'needs' ? needsScreen() : r[0] === 'capacity' ? capacity() : r[0] === 'shift' ? shiftScreen() : r[0] === 'line' ? lineScreen(r[1]) : stationScreen(r[1]);
    document.title = (TITLES[r[0]] || (r[0] === 'line' ? 'Line ' + lname(r[1]) : r[1])) + ' · control room (prototype)';
    censusShow(cres);
    if (keep) {
      open.forEach(function (k) { var d = main.querySelector('details[data-k="' + k + '"]'); if (d) { d.open = true; } });
      var el = key ? findByKey(key) : null;
      if (el) { el.focus({ preventScroll: true }); }
      window.scrollTo(0, y);
    }
    return r;
  }
  /* A new address: a new screen starts at the top with the focus on the main
     region. A new selection on the same screen keeps focus and scroll. */
  function go() {
    var before = lastScreen, r0 = route(), same = before === r0[0] + '|' + (r0[0] === 'needs' ? '' : r0[1]), back = popped;
    popped = false;
    if (before !== null && !same) { scrollMem[before] = window.scrollY; }
    if (dlg) { closeDialog(true); }
    var r = render(same);
    lastScreen = r[0] + '|' + (r[0] === 'needs' ? '' : r[1]);
    /* Going back in the history returns to the place the owner left. */
    if (!same) { window.scrollTo(0, back && scrollMem[lastScreen] ? scrollMem[lastScreen] : 0); if (before !== null) { $('main').focus({ preventScroll: true }); } }
    if (r[0] === 'needs' && r[1] === 'standing') { var sd = $('standing'); if (sd) { sd.open = true; sd.querySelector('summary').focus(); sd.scrollIntoView(); } return; }
    if (r[0] === 'needs' && r[1]) {
      var n = findNeed(r[1]), row = $('main').querySelector('a.need-row[aria-current="true"]');
      if (n && phone()) { openDialog('Detail of the row', detail(n).replace('id="detail-h" tabindex="-1"', ''), row ? keyOf(row) : null, 'need'); }
      else if (row && !same) { row.focus(); }
    }
  }

  document.addEventListener('click', function (ev) {
    var t = ev.target, el;
    if (t.closest('.skip')) { ev.preventDefault(); $('main').focus(); return; }
    if (t.closest('#fresh')) { var sp = $('sources'); sp.hidden = !sp.hidden; $('fresh').setAttribute('aria-expanded', String(!sp.hidden)); return; }
    if (!t.closest('#sources')) { $('sources').hidden = true; $('fresh').setAttribute('aria-expanded', 'false'); }
    if (t.closest('[data-close]') || t.id === 'scrim') { closeDialog(); return; }
    if (t.closest('#fresh-snap')) { freshSnapshot(); return; }
    if ((el = t.closest('button[data-act]'))) {
      if (el.disabled) { return; }
      var p = preview(el.getAttribute('data-act'), el.getAttribute('data-arg'));
      if (dlg && $('sheet').contains(el)) { var op = dlg.opener, kd = dlg.kind; closeDialog(true); openDialog(p[0], p[1], op, kd); }
      else { openDialog(p[0], p[1], el.closest('#main') ? keyOf(el) : el, 'act'); }
      return;
    }
    if ((el = t.closest('[data-shift]'))) { shift = el.getAttribute('data-shift'); keepView(); render(true); return; }
    if ((el = t.closest('[data-kind]'))) { logKind = el.getAttribute('data-kind'); keepView(); render(true); return; }
    /* The same row again: the address does not change, so open its detail here. */
    if ((el = t.closest('a.need-row')) && el.getAttribute('href') === location.hash) { ev.preventDefault(); go(); }
  });
  document.addEventListener('keydown', function (ev) {
    if (ev.key === 'Escape') {
      if (dlg) { ev.preventDefault(); closeDialog(); return; }
      if (!$('sources').hidden) { $('sources').hidden = true; $('fresh').setAttribute('aria-expanded', 'false'); $('fresh').focus(); }
      return;
    }
    if (ev.key === 'Tab' && dlg) {
      var f = focusables($('sheet')), i = f.indexOf(document.activeElement);
      if (!f.length) { ev.preventDefault(); return; }
      if (ev.shiftKey && i <= 0) { ev.preventDefault(); f[f.length - 1].focus(); }
      else if (!ev.shiftKey && (i === f.length - 1 || i < 0)) { ev.preventDefault(); f[0].focus(); }
    }
  });

  /* The first fresh snapshot of the new stream epoch: every source is read
     again, and only then are the actions on. */
  function freshSnapshot() {
    /* A source that was only out of reach comes back. A source that failed stays failed. */
    window.SFU.sources.forEach(function (k, i) { if (D.observed[k].status === 'lost') { D.observed[k] = { age: 2 + 3 * i, status: 'ok' }; } });
    D.live.connected = true; D.live.snapshot = { epoch: D.live.streamEpoch, scope: D.live.scope, age: 2, healthy: true, store: 'ok', auto: true };
    render(true); $('fresh').focus();
  }
  function setState(s) { stateName = s; failSet = null; D = project(window.SFU.build(s)); broken = false; if (dlg) { closeDialog(true); } render(true); }
  /* One source fails or comes back. The others keep what they had. */
  function setSource(k, fail) {
    var list = (D.failed || []).filter(function (x) { return x !== k; }), byId = {};
    if (fail) { list.push(k); }
    /* Only what this one source owns is taken from a fresh reading. Every other value on the page stays as it is. */
    var N = project(window.SFU.build(stateName, { failed: list }));
    N.stations.forEach(function (s) { byId[s.id] = s; });
    D.observed[k] = fail || !D.live.connected || N.observed[k].status === 'ok' ? N.observed[k] : { age: 3, status: 'ok' };
    if (k === 'windows') { D.stations.forEach(function (s) { var n = byId[s.id]; if (n && s.ctx.known && n.ctx.known) { s.ctx.measured = n.ctx.measured; } }); }
    if (k === 'quota') { D.quota.forEach(function (q) { var n = N.quota.filter(function (x) { return x.account === q.account; })[0]; if (n) { q.age = n.age; } }); }
    if (k === 'panes') {
      D.stations.forEach(function (s) { var n = byId[s.id]; if (n) { s.state = n.state; s.selfReported = n.selfReported; } });
      D.needs = D.needs.filter(function (n) { return n.kind !== 'Your turn'; }).concat(N.needs.filter(function (n) { return n.kind === 'Your turn'; }));
    }
    D.failed = list;
    if (dlg) { closeDialog(true); } render(true);
    return list;
  }
  /* The period and the type filter of Shift activity survive a reload. They are not private. */
  function keepView() { try { sessionStorage.setItem('sfu-shift', shift); sessionStorage.setItem('sfu-kind', logKind); } catch (e) { /* storage is optional */ } }
  try {
    var s0 = sessionStorage.getItem('sfu-shift'), k0 = sessionStorage.getItem('sfu-kind');
    if (['4 hours', '8 hours', '24 hours', '7 days'].indexOf(s0) >= 0) { shift = s0; }
    if (k0 === 'all' || window.SFU.kinds.indexOf(k0) >= 0) { logKind = k0; }
  } catch (e) { /* storage is optional */ }
  var sel = $('proto-state');
  sel.innerHTML = window.SFU.states.map(function (s) { return '<option value="' + s[0] + '">' + s[1] + '</option>'; }).join('');
  sel.addEventListener('change', function () { setState(sel.value); try { sessionStorage.setItem('sfu-state', sel.value); } catch (e) { /* storage is optional */ } });
  var first = 'normal';
  try { first = sessionStorage.getItem('sfu-state') || 'normal'; } catch (e) { /* storage is optional */ }
  if (!window.SFU.states.some(function (s) { return s[0] === first; })) { first = 'normal'; }
  sel.value = first;
  window.addEventListener('popstate', function () { popped = true; });
  window.addEventListener('hashchange', go);
  var wasPhone = phone();
  window.addEventListener('resize', function () { if (phone() !== wasPhone) { wasPhone = phone(); render(true); } });
  /* Hooks for the checks. */
  window.SFUsetState = function (s) { sel.value = s; setState(s); };
  window.SFUdata = function () { return D; };
  window.SFUfail = function (k) { return setSource(k, true); };
  window.SFUrecover = function (k) { return setSource(k, false); };
  window.SFUsnapshot = function (o) { D.live.connected = true; D.live.snapshot = o; render(true); return { on: actionsOn(), why: offWhy() }; };
  window.SFUmutate = function (f) { f(D); render(true); return window.SFUcensus; };
  window.SFUneeds = function () { return needItems().map(function (n) { return { id: n.id, key: n.key, gate: n.gate, w: n.w.length, group: n.group, newest: n.newest }; }); };
  window.SFUproject = project;
  window.SFUbreak = function () { D.stations.push(JSON.parse(JSON.stringify(D.stations[0]))); broken = true; render(true); return window.SFUcensus; };
  stateName = first; D = project(window.SFU.build(first));
  go();
})();
