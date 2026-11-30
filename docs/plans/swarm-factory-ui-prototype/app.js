/* Prototype of the swarm view as a factory control room. Static: no network
   request, no build step, invented data from data.js. Screens are chosen by
   the address fragment: #plant, #needs, #needs-ROW, #capacity, #shift (the old
   #log still works), #line-ID (the old #line-NAME still works),
   #station-agent-N. */
(function () {
  'use strict';

  var D = null, stateName = 'normal', selNeed = null, logKind = 'all', shift = '8 hours', broken = false;
  var lastScreen = null, dlg = null, scrollMem = {}, popped = false;
  var ORDER = ['needs', 'stalled', 'working', 'finished', 'idle'];
  var WORD = { needs: 'needs you', stalled: 'stalled', working: 'working', finished: 'finished', idle: 'idle' };
  var SRC = { assignment: 'the assignment that it owns', task: 'reported by the agent', prompt: 'first line of your prompt', request: 'the request that it holds',
    message: 'its last message', none: '' };
  var GROUPS = [
    ['answer', 'Answer', 'a question or a decision that only you can give'],
    ['unblock', 'Unblock', 'an agent waits for your turn in its pane'],
    ['look', 'Look at', 'something stopped; you decide whether to step in']];
  var GORDER = { answer: 0, unblock: 1, look: 2 };
  var REDKIND = { 'Stalled': 1, 'Failed': 1, 'Timed out': 1, 'Stopped': 1 };
  var CAUSE = { 'turn-ended': ' agents have deliveries that failed: the turn ended before they were taken', 'queue-not-taken': ' agents have not taken the deliveries in their queue' };
  var LOGWORD = { completed: 'Completed', decided: 'Decided', reply: 'Reply', started: 'Started', stopped: 'Stopped', handoff: 'Handoff', compaction: 'Compaction', you: 'You' };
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
  /* Actions with an effect need a connection and a snapshot of the stream's epoch. */
  function actionsOn() { return D.live.connected && D.live.snapshotEpoch === D.live.streamEpoch; }
  function stateWord(s) { return s.selfReported && s.state === 'working' ? 'busy' : WORD[s.state]; }

  /* ---------- census and its self-check ---------- */
  function historic(s) { return s.ctx.known && s.ctx.measured >= 1440; }
  function freshCtx(s) { return s.ctx.known && s.ctx.measured < 1440; }
  function risk(s) { return freshCtx(s) && s.ctx.pct >= 90; }
  function bySubscription() {
    var rows = D.quota.map(function (q) { return { account: q.account, n: 0 }; }), unknown = 0, noRow = [];
    D.stations.forEach(function (s) {
      if (!s.account) { unknown++; return; }
      var r = rows.filter(function (x) { return x.account === s.account; })[0];
      if (r) { r.n++; } else { noRow.push(s.id); }
    });
    return { rows: rows, unknown: unknown, noRow: noRow };
  }
  function bands() {
    var b = BANDS.map(function () { return 0; }), hist = 0, unk = 0;
    D.stations.forEach(function (s) {
      if (!s.ctx.known) { unk++; } else if (historic(s)) { hist++; }
      else { BANDS.forEach(function (x, i) { if (s.ctx.pct >= x[1] && s.ctx.pct < x[2]) { b[i]++; } }); }
    });
    return { b: b, historic: hist, unknown: unk };
  }
  function censusCheck() {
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
    if (sub.noRow.length) { errs.push(sub.noRow.length + ' agents name a subscription that has no quota row'); }
    if (inSubs !== total) { errs.push('the subscriptions hold ' + inSubs + ' agents, the total is ' + total); }
    var bd = bands(), inBands = bd.historic + bd.unknown; bd.b.forEach(function (n) { inBands += n; });
    if (inBands !== total) { errs.push('the context bands hold ' + inBands + ' agents, the total is ' + total); }
    D.needs.forEach(function (n) { var w = {}; waiters(n).forEach(function (x) { if (w[x.id] || !station(x.id)) { errs.push('row ' + n.id + ' has a waiter that is not one online agent'); } w[x.id] = 1; }); });
    if (D.state === 'hundred' && (total !== 100 || D.lines.length !== 13)) { errs.push('the state "100 agents" has ' + total + ' agents in ' + D.lines.length + ' lines'); }
    var res = { ok: !errs.length, errors: errs, total: total, lines: D.lines.length, inLines: inLines, inStates: inStates, inSubscriptions: inSubs, inBands: inBands, unknownSubscription: sub.unknown };
    window.SFUcensus = res;
    document.documentElement.setAttribute('data-census', res.ok ? 'ok' : 'fail');
    var box = $('selfcheck');
    if (res.ok) { box.hidden = true; box.innerHTML = ''; }
    else {
      console.error('Census self-check failed: ' + errs.join('; '));
      box.hidden = false;
      box.innerHTML = '<strong>The counts on this page do not add up.</strong> <span>' + esc(errs.join('. ')) + '. Do not trust the totals.</span>';
    }
    return res;
  }

  /* ---------- needs you ---------- */
  /* Waiting: distinct online agents with a directed request that has no reply
     yet, or with a registered wait. Read from the agents' own records. */
  function waiters(n) {
    var out = [], ids = n.members ? n.members.map(function (m) { return m.id; }) : [n.id];
    D.stations.forEach(function (s) {
      var how = null;
      s.asked.forEach(function (a) { if (ids.indexOf(a.need) >= 0) { how = 'asked, no reply yet'; } });
      s.regWaits.forEach(function (a) { if (ids.indexOf(a.need) >= 0) { how = how || 'registered wait'; } });
      if (how) { out.push({ id: s.id, how: how }); }
    });
    return out;
  }
  /* Rows with the same cause are one group. Order: what only the owner can
     give comes first, then the rows with the most agents waiting, then age. */
  function needItems() {
    var by = {}, out = [];
    D.needs.forEach(function (n) { if (n.cause) { (by[n.cause] = by[n.cause] || []).push(n); } });
    D.needs.forEach(function (n) {
      var g = n.cause && by[n.cause].length > 1 ? by[n.cause] : null;
      if (!g) { out.push(n); return; }
      if (g[0] !== n) { return; }
      out.push({ id: 'g-' + n.cause, group: n.group, kind: n.kind, members: g, cause: n.cause, title: g.length + (CAUSE[n.cause] || ' rows with the same cause'),
        age: g.reduce(function (m, x) { return Math.max(m, x.age); }, 0), acts: [],
        detail: 'These ' + g.length + ' rows have the same cause, so the page shows them as one row. Each one keeps its own detail.' });
    });
    out.forEach(function (n) { n.w = waiters(n); });
    return out.sort(function (a, b) { return GORDER[a.group] - GORDER[b.group] || b.w.length - a.w.length || b.age - a.age; });
  }
  function standingCount() { return D.standing.reduce(function (m, g) { return m + g.count; }, 0); }
  function sev(n) { return REDKIND[n.kind] ? 'red' : 'amber'; }
  function where(n) { return n.members ? plural(n.members.length, 'agent') + ' · oldest ' + age(n.age) : lname(n.line) + ' · ' + n.station; }
  function needRow(n) {
    var cur = selNeed === n.id || (n.members && n.members.some(function (m) { return m.id === selNeed; }));
    return '<li><a class="row need-row' + (cur ? ' sel' : '') + '" href="#needs-' + n.id + '"' + (cur ? ' aria-current="true"' : '') + '>' +
      '<span class="kind k-' + sev(n) + '">' + esc(n.kind) + '</span>' +
      '<span class="title">' + esc(n.title) + '</span>' +
      '<span class="where clip muted">' + esc(where(n)) + '</span>' +
      '<span class="age num">' + (n.age >= 1440 ? 'open ' : '') + age(n.age) + '</span>' +
      '<span class="wait-n">' + (n.w.length ? '<b>' + n.w.length + '</b> waiting' : '<span class="muted">no waiter</span>') + '</span></a></li>';
  }
  function findNeed(id) {
    var items = needItems(), i, j;
    for (i = 0; i < items.length; i++) { if (items[i].id === id) { return items[i]; } }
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
      h += '<p>' + linkLine(n.line) + ' · ' + who(n.station) + ' · ' + (n.age >= 1440 ? 'open for ' : 'for ') + age(n.age) + '</p><p>' + esc(n.detail) + '</p>';
      if (n.partOf) { h += '<p>One of <a href="#needs-' + n.partOf.id + '">' + n.partOf.members.length + ' rows with the same cause</a>.</p>'; }
    }
    h += n.w.length ? '<p class="sublabel">Waiting (' + n.w.length + ')</p><ul class="plain">' + n.w.map(function (w) { return '<li>' + who(w.id) + ' <span class="muted">' + w.how + '</span></li>'; }).join('') + '</ul>'
      : '<p class="muted">No online agent has asked with no reply yet, and none has a registered wait on this row.</p>';
    var a = (n.acts || []).map(function (t, i) {
      var arg = t === 'ack' || t === 'cancel' ? n.delivery : t === 'board' ? n.id : n.station;
      return actBtn(t, arg, t === 'write' ? (n.kind === 'Decision' || n.kind === 'Question' ? 'Write your answer to ' : 'Write to ') + n.station : null, i === 0);
    });
    if (!n.members && station(n.station)) { a.push('<a class="btn ghost" href="#station-' + n.station + '">Open ' + n.station + '</a>'); }
    return h + actions(a);
  }

  /* ---------- actions: each one opens its own preview ---------- */
  var ACTLABEL = { write: 'Write to the agent', ack: 'Read and acknowledge', cancel: 'Cancel one delivery', reply: 'Reply', board: 'Open the question on the board', usage: 'Open the usage page', tracker: 'Open in the tracker' };
  var BROWSE = { usage: 1, tracker: 1 };
  function actBtn(type, arg, label, primary) {
    var off = !actionsOn() && !BROWSE[type];
    return '<button type="button" class="' + (primary ? '' : 'ghost') + '" data-act="' + type + '" data-arg="' + esc(arg || '') + '"' + (off ? ' disabled aria-describedby="off-why"' : '') + '>' + esc(label || ACTLABEL[type]) + '</button>';
  }
  function actions(list) {
    if (!list.length) { return ''; }
    return '<div class="actions">' + list.join('') + '</div>' + (actionsOn() ? '' : '<p class="off-note">Actions with an effect are off: the page is not live. They come back with the first fresh snapshot.</p>');
  }
  function delivery(id) { return D.messages.filter(function (m) { return m.id === id; })[0] || null; }
  function preview(type, arg) {
    var s = station(arg), l = s ? line(s.line) : null, m, h = '';
    var proto = '<p class="proto-note">Prototype: this is a preview with invented data. Nothing is sent.</p>';
    if (type === 'write') {
      if (!s) { return ['Write to ' + arg, '<p>' + esc(arg) + ' is not online, so there is nobody to write to.</p>']; }
      if (!l || l.kind !== 'campaign') {
        return ['Write to ' + s.id + ': not available today', '<p><b>Not available today.</b> ' + s.id + ' is in no campaign. Writing from this page to an agent in no campaign needs an owner decision.</p><p>Today you can write to it in its pane: ' + esc(pane(s)) + '.</p>' + proto];
      }
      return ['Write to ' + s.id, '<p>To <b class="mono">' + s.id + '</b>, a member of the campaign ' + esc(l.name) + '. One recipient. This operation exists today for members of a campaign.</p>' +
        '<label class="field"><span>Your message</span><textarea rows="3" id="w-text" placeholder="Write here"></textarea></label>' +
        '<p>The agent does not get it at once. It is delivered at the next turn of the agent. If the agent takes no turn, the message waits in its queue and its age shows on this page.</p>' +
        '<div class="actions"><button type="button" disabled>Send (off in the prototype)</button></div>' + proto];
    }
    if (type === 'ack') {
      var inbox = D.messages.filter(function (x) { return x.to === 'you'; }).sort(function (a, b) { return a.t < b.t ? -1 : 1; });
      if (!inbox.length) { return ['Read and acknowledge', '<p>No delivery to you is open.</p>' + proto]; }
      h = '<p><b>Only the oldest delivery to you can be acknowledged.</b> Your inbox is first in, first out. An acknowledgement is not a reply: the sender still has no answer.</p><ol class="fifo">' +
        inbox.map(function (x, i) {
          return '<li' + (x.id === arg ? ' class="sel"' : '') + '><span class="num muted">' + x.t + '</span> <span class="mono">' + x.from + '</span> · ' + x.kind + (x.id === arg ? ' · <b>this row</b>' : '') +
            '<div class="muted">' + esc(x.text) + '</div>' +
            (i === 0 ? '<button type="button" disabled>Acknowledge the oldest (off in the prototype)</button>' : '<span class="muted">Not yet: ' + plural(i, 'older delivery', 'older deliveries') + ' come first.</span>') + '</li>';
        }).join('') + '</ol>';
      return ['Read and acknowledge', h + proto];
    }
    if (type === 'cancel') {
      m = delivery(arg);
      if (!m) { return ['Cancel one delivery', '<p>This delivery is not in what the page has read.</p>' + proto]; }
      if (!/not taken/.test(m.state)) { return ['Cancel one delivery: not possible', '<p>This delivery is final: its state is "' + m.state + '". Only a delivery that is still in a queue can be cancelled.</p>' + proto]; }
      return ['Cancel one delivery', '<p>A cancel is for one delivery to one recipient. Check it before you cancel.</p><dl class="kv"><dt>Delivery</dt><dd>' + m.kind + ' of ' + m.t + '</dd><dt>From</dt><dd class="mono">' + m.from + '</dd><dt>Recipient</dt><dd><span class="mono">' + m.to + '</span> (one recipient)</dd><dt>State now</dt><dd>' + m.state + '</dd><dt>Content</dt><dd>' + esc(m.text) + '</dd><dt>After the cancel</dt><dd>' + m.to + ' never gets it. ' + m.from + ' is told that the operator cancelled it.</dd><dt>Who may cancel</dt><dd>You, as the operator of the campaign. If the state has changed when you confirm, nothing is cancelled and the page shows the new state.</dd></dl>' +
        '<div class="actions"><button type="button" disabled>Cancel this delivery (off in the prototype)</button></div>' + proto];
    }
    if (type === 'reply') {
      return ['Reply: not available today', '<p><b>Not available today.</b> A reply from this page that names its request needs an owner decision.</p><p>Today you can answer ' + (s ? 'in the pane of ' + s.id + ' (' + esc(pane(s)) + ')' : 'in the pane of the agent') + ', or acknowledge the delivery. An acknowledgement is not a reply.</p>' + proto];
    }
    if (type === 'board') { return ['Open the question on the board', '<p>This leaves the page. The question opens on the board, and you answer it there. The link carries the number of the question and nothing else.</p><p class="mono">board · question ' + esc(arg) + '</p>' + proto]; }
    if (type === 'tracker') { return ['Open ' + arg + ' in the tracker', '<p>This leaves the page and opens the item <b class="mono">' + esc(arg) + '</b> in the tracker. The link carries the item number and nothing else.</p>' + proto]; }
    return ['Open the usage page', '<p>This leaves the page and opens the usage page of this machine. It has the detail by day and by subscription. The link carries no data from this page.</p>' + proto];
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
  function marks(list) { return '<span class="marks" aria-hidden="true">' + list.map(function (s) { return mk(s.state); }).join('') + '</span>'; }
  function pane(s) { var m = /^w(\d+):p(\d+)$/.exec(s.pane); return m ? 'Herdr #' + m[1] + ' · tab ' + m[2] : s.pane; }
  function summary(st) { var c = count(st); return ORDER.filter(function (k) { return c[k]; }).map(function (k) { return c[k] + ' ' + (k === 'working' && panesFailed() ? 'busy' : WORD[k]); }).join(', '); }
  function ctxAge(s) { return 'measured ' + age(s.ctx.measured) + ' ago' + (failed('windows') ? ', reader failed at ' + D.observed.windows.at : ''); }
  function ctxCell(s) {
    if (!s.ctx.known) { return '<span class="muted">not known</span>'; }
    if (historic(s)) { return '<span class="muted">' + s.ctx.pct + '% used · historic, ' + ctxAge(s) + '</span>'; }
    var hot = risk(s);
    return '<span class="ctxbar' + (hot ? ' hot' : '') + '" aria-hidden="true"><i style="width:' + s.ctx.pct + '%"></i></span><span class="num' + (hot ? ' red' : '') + '">' + (hot ? '<b>' : '') + s.ctx.pct + '% used' + (hot ? '</b>' : '') + '</span>' +
      '<div class="src">' + ctxAge(s) + (s.ctx.compactions ? ' · ' + plural(s.ctx.compactions, 'compaction') : '') + '</div>';
  }
  function refBtn(ref) { return ref ? '<button type="button" class="ref" data-act="tracker" data-arg="' + ref + '">' + ref + '</button>' : ''; }
  function logRow(e) {
    return '<li class="row log-row"><span class="num muted">' + e.t + '</span><span class="lk l-kind">' + LOGWORD[e.kind] + '</span>' +
      '<span class="l-where clip">' + linkLine(e.line) + '</span><span class="l-text">' + esc(e.text) + '<span class="src"> · source: ' + e.src + '</span></span><span class="l-ref">' + refBtn(e.ref) + '</span></li>';
  }
  /* The separate words for waits: asked with no reply yet, registered wait, fan-in. */
  function waitRows(list) {
    var out = [];
    list.forEach(function (s) {
      s.asked.forEach(function (a) { out.push({ since: a.since, h: '<li class="pair"><span class="kind">Asked, no reply yet</span><span>' + who(s.id) + ' asked ' + who(a.to) + ' for ' + esc(a.what) + '</span><span class="num muted">' + age(a.since) + '</span></li>' }); });
      s.regWaits.forEach(function (a) { out.push({ since: a.since, h: '<li class="pair"><span class="kind">Registered wait</span><span>' + who(s.id) + ' waits on ' + who(a.on) + ' for ' + esc(a.what) + '</span><span class="num muted">' + age(a.since) + '</span></li>' }); });
      s.fanin.forEach(function (f) {
        var left = f.total - (f.cancelled || 0);
        out.push({ since: f.since, h: '<li class="pair"><span class="kind">Fan-in · ' + f.state + '</span><span>' + who(s.id) + ' · ' + esc(f.what) + ': <b>' + f.replied + ' of ' + left + ' replied</b>' +
          (f.cancelled ? ' · ' + f.cancelled + ' of ' + f.total + ' cancelled' : '') + (f.missing.length ? ' · no reply yet from ' + f.missing.map(who).join(', ') : '') + (f.note ? '<div class="src">' + esc(f.note) + '</div>' : '') + '</span><span class="num muted">' + age(f.since) + '</span></li>' });
      });
    });
    return out.sort(function (a, b) { return b.since - a.since; }).map(function (x) { return x.h; });
  }
  function msgRow(m) {
    var canCancel = m.to !== 'you' && /not taken/.test(m.state);
    return '<li class="msg"><span class="num muted">' + m.t + '</span><span>' + who(m.from) + ' <span class="muted">to</span> ' + who(m.to) + ' <span class="muted">· ' + m.kind + (m.req ? ' to request ' + m.req : '') + '</span></span>' +
      '<span class="m-text">' + esc(m.text) + '</span><span class="m-state ' + (m.state === 'failed' ? 'red' : m.to === 'you' ? 'amber' : 'muted') + '">' + m.state +
      (canCancel ? ' ' + actBtn('cancel', m.id, 'Cancel this delivery') : m.to === 'you' ? ' ' + actBtn('ack', m.id) : '') + '</span></li>';
  }
  function offNote(html) { return /data-act/.test(html) && /disabled/.test(html) ? '<p class="off-note">Actions with an effect are off: the page is not live. They come back with the first fresh snapshot.</p>' : ''; }

  /* ---------- plant ---------- */
  function plant() {
    var all = D.stations, c = count(all), total = all.length, h = '', bar = '', legend = '';
    ORDER.forEach(function (k) {
      if (panesFailed() && (k === 'needs' || k === 'finished')) { return; }
      if (c[k]) { bar += '<i class="seg-' + k + '" style="flex:' + c[k] + ' 1 0"></i>'; }
      legend += '<span' + (c[k] ? '' : ' class="zero"') + '>' + mk(k).replace('<i ', '<i aria-hidden="true" ') + '<b>' + c[k] + '</b> ' + (k === 'needs' ? (c[k] === 1 ? 'needs you' : 'need you') : k === 'working' && panesFailed() ? 'busy' : WORD[k]) + '</span>';
    });
    var items = needItems(), answers = items.filter(function (n) { return n.group === 'answer'; }).length;
    var wset = {}; items.forEach(function (n) { n.w.forEach(function (w) { wset[w.id] = 1; }); }); var behind = Object.keys(wset).length;
    var low = null; D.quota.forEach(function (q) { if (q.age >= 1440) { return; } q.windows.forEach(function (w) { if (!low || w.left < low.left) { low = { left: w.left, account: q.account, name: w.name, age: q.age }; } }); });
    var hot = all.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), bd = bands();
    var T = D.totals['8 hours'], helpers = all.filter(function (s) { return s.countedHelper; }).length, overlap = all.filter(function (s) { return s.alsoIn.length; }).length;

    h += '<section class="band"><div class="head"><h1>Plant</h1><span class="muted">' + (total ? plural(total, 'agent') + ' online in ' + plural(D.lines.length, 'line') : 'no agent online') + '</span></div><div class="now">';
    h += '<div><h2 class="plate">Agents by state</h2>';
    if (total) {
      h += '<div class="statebar" aria-hidden="true">' + bar + '</div><div class="legend">' + legend + '</div>';
      if (panesFailed()) { h += '<p class="note">Pane state is not readable since ' + D.observed.panes.at + '. Each agent is shown as it reported itself: busy or idle. An agent that waits for your turn, or that has finished, looks idle here.</p>'; }
      if (overlap || helpers) { h += '<p class="note">' + (overlap ? plural(overlap, 'agent') + ' in two campaigns ' + (overlap === 1 ? 'is' : 'are') + ' counted once. ' : '') + (helpers ? '<b>' + plural(helpers, 'helper conversation') + ' are counted as agents.</b> The page cannot yet tell every helper from an agent, so the count may be too high by that many.' : '') + '</p>'; }
    } else {
      h += '<p class="note">No agent is online. The last one stopped at ' + D.lastStop + '. Rows that need you and the activity of the shift are still below.</p>';
    }
    h += '</div>';
    h += '<a class="tile' + (items.length ? ' alarm' : '') + '" href="#needs"><span class="plate">Needs you</span><span class="big">' + items.length + '</span><span class="tp">' +
      (items.length ? plural(answers, 'question or decision', 'questions and decisions') + ' for you' + (behind ? ' · ' + plural(behind, 'agent') + ' waiting' : '') : 'nothing waits on you') + '</span></a>';
    h += '<a class="tile" href="#capacity"><span class="plate">Capacity</span>' +
      (low ? '<span class="big' + (low.left < 15 ? ' amber' : '') + '">' + low.left + '%<small>left on ' + low.account + '</small></span>' : '<span class="big muted">?</span>') +
      '<span class="tp">' + (low ? (100 - low.left) + '% used · ' + (low.name ? 'window: ' + low.name.toLowerCase() : 'a window with no name') + ' · read ' + age(low.age) + ' ago' + (failed('quota') ? ', reader failed' : '') + '<br>' : '') +
      (hot.length ? '<span class="red"><b>' + hot[0].id + ' ' + hot[0].ctx.pct + '% of context used</b></span>, ' + ctxAge(hot[0]) + (hot.length > 1 ? ' · ' + (hot.length - 1) + ' more' : '') : 'no agent at 90% of context or more') +
      (bd.unknown ? ' · ' + bd.unknown + ' not known' : '') + '</span></a>';
    h += '<a class="tile" href="#shift"><span class="plate">Shift activity</span><span class="big">' + T.completed + '<small>completed</small></span><span class="tp">' + plural(T.reply, 'reply', 'replies') + ' · ' + T.decided + ' decided in the last 8 hours</span></a>';
    h += '</div></section>';

    var cap = phone() ? 2 : 4, st = standingCount();
    h += '<section class="band"><h2 class="plate">Needs you <b>' + items.length + ' current</b>' + (items.length ? '<a class="more" href="#needs">All ' + items.length + '</a>' : '') + '</h2>';
    if (items.length) {
      h += '<ul class="rows plant-needs">' + items.slice(0, cap).map(needRow).join('') + '</ul>';
      if (items.length > cap) { h += '<p class="omitted"><a href="#needs">' + plural(items.length - cap, 'more current row is', 'more current rows are') + ' not shown here: open all ' + items.length + '</a></p>'; }
    } else { h += '<p class="quiet-line">Nothing needs you.</p>'; }
    if (st) { h += '<p class="omitted"><a href="#needs-standing">' + st + ' standing rows are folded</a> <span class="muted">older than 24 hours with no waiter, or a stopped agent with no waiter</span></p>'; }
    h += '</section>';

    h += '<section class="band"><h2 class="plate">Lines</h2>';
    if (!D.lines.length) { h += '<p class="quiet-line">No line has an agent online.</p>'; }
    else {
      h += '<div class="thead line-grid" aria-hidden="true"><span>Line</span><span>Agents</span><span>Now</span><span>Queue</span><span>Context at risk now</span><span>Last activity</span></div><ul class="rows">';
      var rowsL = D.lines.map(function (l) {
        var ls = ofLine(l.id), cc = count(ls), nr = D.needs.filter(function (n) { return n.line === l.id; }).length;
        return { l: l, st: ls, c: cc, nr: nr, score: (cc.needs + cc.stalled + nr) * 1000 + cc.working * 10 + ls.length };
      }).sort(function (a, b) { return b.score - a.score; });
      /* A quiet line: every agent is idle, none is at risk, nothing is in a queue, no row needs the owner. */
      rowsL.forEach(function (r) {
        var pendq = 0; r.st.forEach(function (s) { pendq += s.queue.pending; });
        r.quiet = r.st.length > 0 && r.c.idle === r.st.length && !pendq && !r.nr && !r.st.some(risk);
      });
      var quiet = rowsL.filter(function (r) { return r.quiet; });
      if (quiet.length < 3) { quiet = []; }
      rowsL.forEach(function (r) {
        if (quiet.indexOf(r) >= 0) { return; }
        var l = r.l, ls = sorted(r.st), off = D.offline[l.id] || 0, pend = 0, old = 0;
        ls.forEach(function (s) { pend += s.queue.pending; old = Math.max(old, s.queue.oldest); });
        var rk = ls.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), unk = ls.filter(function (s) { return !s.ctx.known; }).length, hist = ls.filter(historic).length;
        var last = ''; for (var i = 0; i < D.log.length; i++) { if (D.log[i].line === l.id) { last = D.log[i].t; break; } }
        h += '<li class="row line-grid line-row">' +
          '<span class="c-name"><a class="name" href="#line-' + l.id + '">' + esc(l.name) + '</a>' + (l.kind === 'project' ? '<span class="tag">project</span>' : '') + '</span>' +
          '<span class="c-marks">' + marks(ls) + (off ? '<span class="muted off">' + (ls.length ? '+' : '') + off + ' offline</span>' : '') + '</span>' +
          '<span class="c-now counts">' + (ls.length ? '<b>' + ls.length + '</b> ' + (ls.length === 1 ? 'agent' : 'agents') + ': ' + summary(ls) : '<span class="muted">no agent online</span>') + '</span>' +
          '<span class="c-queue counts' + (pend ? '' : ' zero') + '">' + (pend ? '<b>' + pend + '</b> in queue · oldest ' + age(old) : '<span class="muted">none</span>') + '</span>' +
          '<span class="c-ctx counts">' + (rk.length ? '<a class="mono" href="#station-' + rk[0].id + '">' + rk[0].id + '</a> <b class="red">' + rk[0].ctx.pct + '% used</b> · ' + age(rk[0].ctx.measured) + ' ago' + (rk.length > 1 ? ' · +' + (rk.length - 1) : '') : '<span class="muted">none</span>') +
            (unk ? '<span class="muted"> · ' + unk + ' not known</span>' : '') + (hist ? '<span class="muted"> · ' + hist + ' historic</span>' : '') + '</span>' +
          '<span class="c-last num muted">' + (last || '–') + '</span></li>';
      });
      h += '</ul>';
      if (quiet.length) {
        var qa = 0; quiet.forEach(function (r) { qa += r.st.length; });
        h += '<div class="quiet-lines"><h3 class="plate">Idle lines <b>' + quiet.length + ' lines · ' + plural(qa, 'agent') + ', all idle</b></h3><ul class="ql">' +
          quiet.sort(function (a, b) { return b.st.length - a.st.length; }).map(function (r) {
            return '<li class="qitem"><a class="name" href="#line-' + r.l.id + '">' + esc(r.l.name) + '</a>' + marks(r.st.slice(0, 30)) + '<span class="num muted">' + r.st.length + ' idle</span></li>';
          }).join('') + '</ul></div>';
      }
    }
    h += '</section>';

    /* At most three entries of the activity, and none on a phone. No prompt line here. */
    var SL = D.log.filter(function (e) { return e.t >= D.shiftStart; });
    h += '<section class="band plant-activity"><h2 class="plate">Shift activity <b>newest 3</b><a class="more" href="#shift">All of the shift</a></h2>' +
      (SL.length ? '<ul class="rows">' + SL.slice(0, 3).map(logRow).join('') + '</ul>' : '<p class="quiet-line">Nothing happened in the last 8 hours.</p>') + '</section>';
    return h;
  }

  /* ---------- line ---------- */
  function lineScreen(id) {
    var l = line(id); if (!l) { return notFound('line ' + id); }
    var st = sorted(ofLine(l.id)), off = D.offline[l.id] || 0, h = '';
    var cur = st.filter(function (s) { return s.state === 'working' && s.work.text; }), also = D.stations.filter(function (s) { return s.alsoIn.indexOf(l.id) >= 0; });
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / line</p><div class="head"><h1>' + esc(l.name) + '</h1>' +
      '<span class="tag">' + (l.kind === 'campaign' ? 'campaign' : l.kind === 'project' ? 'project, no campaign' : 'agents with no project') + '</span>' +
      '<span class="muted">' + plural(st.length, 'agent') + ' online' + (off ? ', ' + off + ' offline' : '') + (l.root ? ' · started ' + l.started + ' h ago' : '') + '</span></div>' +
      (l.purpose ? '<p class="note strong">' + esc(l.purpose) + '</p>' : '') +
      '<p class="nowline">' + (cur.length ? '<span class="state">' + mk('working') + (panesFailed() ? 'Busy now' : 'Working now') + '</span> ' + who(cur[0].id) + ': ' + esc(cur[0].work.text) + (cur.length > 1 ? ' <span class="muted">· ' + (cur.length - 1) + ' more ' + (panesFailed() ? 'busy' : 'working') + '</span>' : '')
        : st.length ? '<span class="muted">No agent of this line works on a named task now.</span>' : '<span class="muted">No agent of this line is online.</span>') + '</p>' +
      (also.length ? '<p class="note">Also in this campaign, but counted in another line: ' + also.map(function (s) { return who(s.id) + ' (counted in ' + linkLine(s.line) + ')'; }).join(', ') + '.</p>' : '') + '</section>';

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
      h += '<div class="thead st-grid" aria-hidden="true"><span>State</span><span>Agent</span><span>Works on</span><span>Holds and queue</span><span>Asked and waits</span><span>Context</span></div><ul class="rows">' + st.map(stationRow).join('') + '</ul>';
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
    s.fanin.forEach(function (f) { w.push('fan-in: ' + f.replied + ' of ' + (f.total - (f.cancelled || 0)) + ' replied' + (f.state !== 'open' ? ' · ' + f.state : '')); });
    return '<li class="row st-grid st-row">' +
      '<span class="c-state state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + ' <span class="muted num">' + age(s.since) + '</span></span>' +
      '<span class="c-agent"><a class="label" href="#station-' + s.id + '">' + s.id + '</a>' + (s.role ? '<div class="role">' + esc(s.role) + '</div>' : '') +
        (s.alsoIn.length ? '<div class="role">also in ' + s.alsoIn.map(lname).join(', ') + '</div>' : '') + (s.helpers.length ? '<div class="role">+ ' + plural(s.helpers.length, 'helper conversation') + '</div>' : '') + (s.countedHelper ? '<div class="role">may be a helper conversation</div>' : '') + '</span>' +
      '<span class="c-work">' + (s.work.text ? esc(s.work.text) + '<div class="src">' + SRC[s.work.src] + '</div>' : '<span class="muted">nothing reported</span>') + '</span>' +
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
    var ms = D.messages.filter(function (m) { return m.from === id || m.to === id; }), mh = ms.map(msgRow).join(''), own = waitRows([s]);
    var toYou = ms.filter(function (m) { return m.from === id && m.to === 'you'; })[0];
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / ' + linkLine(s.line) + ' / agent</p><div class="head"><h1 class="mono">' + s.id + '</h1>' +
      '<span class="state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + ' for ' + age(s.since) + '</span>' + (s.role ? '<span class="muted">' + esc(s.role) + '</span>' : '') + '</div>' +
      (s.selfReported ? '<p class="note">Pane state is not readable since ' + D.observed.panes.at + '. This state is what the agent reported itself.</p>' : '') +
      (s.countedHelper ? '<p class="note">This session may be a helper conversation of another agent. The page counts it as an agent until it can tell.</p>' : '') + '</section>';
    h += '<section class="band two"><div>';
    h += '<div class="block"><h2 class="plate">Works on</h2>' + (s.work.text ? '<p class="worktext">' + esc(s.work.text) + '</p><p class="note">' + SRC[s.work.src] + (s.tracker ? ' · ' + refBtn(s.tracker) : '') + '</p>'
      : '<p class="quiet-line">Nothing reported. The agent gave no task text, holds no request, has sent no message, and no prompt line can be read for its harness.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Holds <b>what it has taken and not finished</b></h2>' + (s.holds.length ? '<ul class="rows">' + s.holds.map(function (x) { return '<li class="gate"><span class="kind">Request</span><span>' + esc(x.what) + '</span><span class="num muted">held for ' + age(x.age) + '</span></li>'; }).join('') + '</ul>' : '<p class="quiet-line">It holds nothing.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Queue <b>deliveries it has not taken</b></h2>' + (s.queue.pending ? '<p class="quiet-line"><b class="num">' + s.queue.pending + '</b> ' + (s.queue.pending === 1 ? 'delivery is' : 'deliveries are') + ' in its queue. The oldest has been there for ' + age(s.queue.oldest) + '.</p>' : '<p class="quiet-line">Its queue is empty.</p>') + '</div>';
    h += '<div class="block"><h2 class="plate">Requests and waits</h2>' +
      (own.length ? '<p class="sublabel">Its own</p><ul class="rows">' + own.join('') + '</ul>' : '') +
      (onIt.length ? '<p class="sublabel">On this agent</p><ul class="rows">' + onIt.join('') + '</ul>' : '') +
      (!own.length && !onIt.length ? '<p class="quiet-line">It has asked nothing that has no reply yet, it has no registered wait, and no agent waits on it.</p>' : '') + '</div>';
    if (s.helpers.length) { h += '<div class="block"><h2 class="plate">Helper conversations <b>' + s.helpers.length + ', not counted as agents</b></h2><ul class="rows">' + s.helpers.map(function (x) { return '<li class="gate"><span class="kind">' + x.name + '</span><span>' + esc(x.task) + '</span><span class="muted">' + x.state + '</span></li>'; }).join('') + '</ul></div>'; }
    h += '<div class="block"><h2 class="plate">Deliveries</h2>' + (ms.length ? '<ul class="rows">' + mh + '</ul>' : '<p class="quiet-line">No delivery in the last 8 hours.</p>') + '</div>';
    h += '</div><div>';
    h += '<div class="block"><h2 class="plate">Context</h2>';
    if (s.ctx.known) {
      var hot = risk(s);
      h += '<span class="big' + (hot ? ' red' : '') + '">' + s.ctx.pct + '%<small>of its context window is used</small></span><div class="gauge' + (hot ? ' hot' : '') + '" aria-hidden="true"><i style="width:' + s.ctx.pct + '%"></i></div>' +
        '<p class="note">' + s.ctx.used + ' thousand of ' + (s.ctx.window >= 1000 ? '1 million' : s.ctx.window + ' thousand') + ' tokens · ' + (100 - s.ctx.pct) + '% left · ' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + ' · ' + ctxAge(s) + '. The mark on the bar is at 90% used.' + (historic(s) ? ' This measurement is historic: older than 24 hours. It is not counted as a risk now.' : '') + '</p>';
    } else { h += '<span class="big muted">?<small>not known</small></span><p class="note">' + esc(s.ctx.reason) + '.</p>'; }
    h += '</div>';
    var acts = [actBtn('write', s.id, 'Write to ' + s.id, true)];
    if (toYou) { acts.push(actBtn('ack', toYou.id)); acts.push(actBtn('reply', s.id, 'Reply to its request')); }
    h += '<div class="block"><h2 class="plate">Agent</h2><dl class="kv"><dt>Line</dt><dd>' + linkLine(s.line) + (l && l.kind !== 'campaign' ? ' (no campaign)' : '') + '</dd>' +
      (s.alsoIn.length ? '<dt>Also in</dt><dd>' + s.alsoIn.map(linkLine).join(', ') + ' (counted once, in ' + esc(lname(s.line)) + ')</dd>' : '') +
      (s.role ? '<dt>Role</dt><dd>' + esc(s.role) + '</dd>' : '') + '<dt>Harness</dt><dd>' + s.harness + ' · ' + s.model + '</dd><dt>Subscription</dt><dd>' + (s.account ? '<a href="#capacity">' + s.account + '</a>' : 'not known') + '</dd>' +
      '<dt>Pane</dt><dd>' + (panesFailed() ? esc(pane(s)) + ' <span class="muted">(last known)</span>' : esc(pane(s))) + '</dd><dt>Online for</dt><dd>' + s.started + ' h</dd></dl>' + actions(acts) + '</div>';
    h += '</div></section>';
    return h;
  }

  /* ---------- needs you ---------- */
  function needsScreen() {
    var items = needItems(), h = '', st = standingCount(), answers = items.filter(function (n) { return n.group === 'answer'; }).length;
    h += '<section class="band"><div class="head"><h1>' + (items.length ? items.length + (items.length === 1 ? ' row needs you' : ' rows need you') : 'Nothing needs you') + '</h1><span class="muted">' +
      (items.length ? plural(answers, 'question or decision', 'questions and decisions') + ' for you come first. Then the rows with the most agents waiting.' : 'A row appears here when an agent asks you something, waits for your turn, or stops.') + '</span></div>' +
      (panesFailed() ? '<p class="note"><b class="amber">Rows of the type "Your turn" are missing.</b> Pane state is not readable since ' + D.observed.panes.at + ', so the page cannot tell which agents wait for you in a pane.</p>' : '') + '</section>';
    h += '<section class="band split"><div class="need-list">';
    GROUPS.forEach(function (g) {
      var rows = items.filter(function (n) { return n.group === g[0]; });
      if (!rows.length) { return; }
      h += '<h2 class="group-h">' + g[1] + ' <b class="num">' + rows.length + '</b><span>' + g[2] + '</span></h2><ul class="rows">' + rows.map(needRow).join('') + '</ul>';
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
    var h = '', all = D.stations, qbad = failed('quota'), bd = bands(), sub = bySubscription();
    var hot = all.filter(risk).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; }), hist = all.filter(historic), unk = all.filter(function (s) { return !s.ctx.known; });
    h += '<section class="band"><div class="head"><h1>Capacity</h1><span class="muted">Context of the agents, quota of the subscriptions, tokens.</span></div></section>';

    h += '<section class="band"><h2 class="plate">Context at risk now <b>' + (all.length ? plural(hot.length, 'agent') + ' at 90% used or more, by a fresh measurement' : 'no agent online') + '</b></h2>';
    if (failed('windows')) { h += '<p class="note"><b class="amber">The reader of context failed at ' + D.observed.windows.at + '.</b> The figures are the last good ones. A new risk cannot be seen until the reader is back.</p>'; }
    if (hot.length) {
      h += '<ul class="rows">' + hot.map(function (s) {
        return '<li class="row hot-row"><a class="mono strong" href="#station-' + s.id + '">' + s.id + '</a><span><b class="red num">' + s.ctx.pct + '% used</b> · ' + (100 - s.ctx.pct) + '% left</span><span>' + ctxAge(s) + '</span><span class="muted">' + linkLine(s.line) + ' · ' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + '</span><span class="state s-' + s.state + '">' + mk(s.state).replace('<i ', '<i aria-hidden="true" ') + stateWord(s) + '</span></li>';
      }).join('') + '</ul>';
    } else if (all.length) { h += '<p class="quiet-line">No agent is at 90% or more by a measurement of the last 24 hours.</p>'; }
    else { h += '<p class="quiet-line">No agent is online, so there is no context to show.</p>'; }
    h += '</section>';

    if (all.length) {
      var max = Math.max.apply(null, bd.b.concat([1]));
      h += '<section class="band"><h2 class="plate">Context of all agents <b>' + (all.length - bd.historic - bd.unknown) + ' fresh · ' + bd.historic + ' historic · ' + bd.unknown + ' not known</b></h2><ul class="rows">' +
        BANDS.map(function (x, i) { return '<li class="band-row"><span>' + x[0] + ' used</span><span class="q-bar' + (i === 3 && bd.b[i] ? ' hotbar' : '') + '" aria-hidden="true"><i style="width:' + Math.round(100 * bd.b[i] / max) + '%"></i></span><span class="num"><b>' + bd.b[i] + '</b> ' + (bd.b[i] === 1 ? 'agent' : 'agents') + '</span></li>'; }).join('') +
        '<li class="band-row apart"><span>Historic: measured more than 24 hours ago</span><span class="muted">' + (hist.length ? hist.slice(0, 4).map(function (s) { return who(s.id) + ' ' + s.ctx.pct + '% used, ' + age(s.ctx.measured) + ' ago'; }).join(' · ') + (hist.length > 4 ? ' · and ' + (hist.length - 4) + ' more' : '') : '') + '</span><span class="num"><b>' + bd.historic + '</b> ' + (bd.historic === 1 ? 'agent' : 'agents') + '</span></li>' +
        '<li class="band-row apart"><span>Not known</span><span class="muted">' + (unk.length ? 'No record that the reader can read. They are not counted as fine.' : '') + '</span><span class="num"><b>' + bd.unknown + '</b> ' + (bd.unknown === 1 ? 'agent' : 'agents') + '</span></li></ul>' +
        '<p class="note">Counts of agents by the share of their context window that is used. The bands hold fresh measurements only. Together with historic and not known they give ' + all.length + ', the number of agents online.</p></section>';
    }

    h += '<section class="band"><h2 class="plate">Quota of each subscription <b>' + (qbad ? 'last good reading, reader failed at ' + D.observed.quota.at : 'read ' + secs(D.observed.quota.age) + ' ago') + '</b></h2>';
    if (qbad) { h += '<p class="note"><b class="amber">The reader of quota failed at ' + D.observed.quota.at + '.</b> Each row shows its last good reading with its age. The token count below has its own reader and is not affected.</p>'; }
    h += '<ul class="rows">';
    D.quota.forEach(function (q) {
      var n = sub.rows.filter(function (r) { return r.account === q.account; })[0].n, old = q.age >= 1440;
      h += '<li class="q-row"><span><span class="acct">' + q.account + '</span><div class="src">' + q.harness + ' · ' + plural(n, 'agent') + ' online</div></span><span class="q-wins">';
      q.windows.forEach(function (w) {
        var used = 100 - w.left, low = w.left < 15 && !old;
        h += '<div class="q-win"><span>' + (w.name ? 'Window: ' + esc(w.name.toLowerCase()) : 'A window with no name') + '<div class="src">applies to: ' + esc(w.applies) + '</div></span>' +
          '<span class="q-bar' + (low ? ' low' : '') + (old ? ' unk' : '') + '" aria-hidden="true">' + (old ? '' : '<i style="width:' + used + '%"></i>') + '</span>' +
          '<span' + (old ? ' class="muted"' : '') + '><b class="num">' + used + '% used</b> · <b class="num' + (low ? ' amber' : '') + '">' + w.left + '% left</b><div class="src">percent of the allowance of this window · resets ' + w.resets + (w.elapsed !== null ? ' · ' + w.elapsed + '% of the window has passed' : ' · the service gives no length for this window') + '</div></span></div>';
      });
      h += '</span><span class="q-age' + (old ? ' amber' : ' muted') + '">' + (old ? '<b>historic:</b> read ' + age(q.age) + ' ago' : 'read ' + age(q.age) + ' ago' + (qbad ? ', last good' : '')) + '</span></li>';
    });
    h += '<li class="q-row"><span><span class="acct">Subscription not known</span><div class="src">' + plural(sub.unknown, 'agent') + ' online</div></span><span class="q-wins muted">No quota can be shown for an agent whose subscription the page does not know.</span><span class="q-age muted">no reading</span></li></ul>' +
      '<p class="note">The agents of all rows together are ' + all.length + ', the number of agents online. A window with no name is a valid reading: the page shows it and does not guess its length. The page shows no price: pricing is not available here.</p></section>';

    var T = D.tokens, tbad = failed('tokens');
    h += '<section class="band"><h2 class="plate">Tokens <b>' + (tbad ? 'not readable' : 'read ' + secs(D.observed.tokens.age) + ' ago') + '</b></h2>' +
      '<p class="tokens"><span class="big">' + T.total + '<small>' + T.unit + '</small></span></p>' +
      '<dl class="kv wide"><dt>Counts</dt><dd>' + T.scope + '</dd><dt>Period</dt><dd>' + T.period + '. ' + T.bucket + '</dd><dt>How exact</dt><dd>' + T.fidelity + '</dd><dt>Age</dt><dd>read ' + secs(D.observed.tokens.age) + ' ago. This reading is separate from the quota reading.</dd></dl>' +
      actions([actBtn('usage', '', 'Open the usage page')]) + '</section>';
    return h;
  }

  /* ---------- shift activity ---------- */
  function shiftScreen() {
    var h = '', T = D.totals[shift], kinds = [['all', 'All']].concat(window.SFU.kinds.map(function (k) { return [k, LOGWORD[k]]; }));
    var L = (D.periodStart[shift] ? D.log.filter(function (e) { return e.t >= D.periodStart[shift]; }) : D.log).filter(function (e) { return logKind === 'all' || e.kind === logKind; });
    var whole = logKind === 'all' ? T.all : T[logKind], shown = L.slice(0, D.logCap);
    h += '<section class="band"><div class="head"><h1>Shift activity</h1><span class="muted">the last</span><span class="chips" role="group" aria-label="Period">' + ['4 hours', '8 hours', '24 hours', '7 days'].map(function (s) { return '<button type="button" class="chip" data-k="shift-' + s + '" data-shift="' + s + '" aria-pressed="' + (s === shift) + '">' + s + '</button>'; }).join('') + '</span></div>' +
      '<h2 class="plate">Totals of the whole period <b>' + (D.periodStart[shift] ? 'from ' + D.periodStart[shift] + ' to ' + D.now + ' · ' : '') + 'counted apart from the list below</b></h2>' +
      '<dl class="tally"><div><dt>assignments completed</dt><dd>' + T.completed + '</dd></div><div><dt>decided</dt><dd>' + T.decided + '</dd></div><div><dt>replies</dt><dd>' + T.reply + '</dd></div><div><dt>started</dt><dd>' + T.started + '</dd></div><div><dt>stopped</dt><dd>' + T.stopped + '</dd></div></dl>' +
      '<p class="note">Completed means: the ledger records the assignment as completed. It does not mean merged or landed on trunk, and a report by an agent alone is not counted.</p>' +
      '<p class="note"><b>Landed on trunk: not available.</b> The page has no evidence of landings. Evidence from the landing tool needs an owner decision.</p>' +
      '<p class="note"><b>Decided: not available before ' + D.decidedFrom + '.</b> The journal of decisions starts on that day' + (shift === '7 days' ? ', and these 7 days start on 26 February. Decisions of the first 3 days are missing from the total.' : '.') + '</p></section>';
    h += '<section class="band"><h2 class="plate">Entries <b>' + (whole ? 'newest ' + shown.length + ' of ' + whole : 'none') + '</b></h2><div class="chips" role="group" aria-label="Type of entry">' + kinds.map(function (k) { return '<button type="button" class="chip" data-k="kind-' + k[0] + '" data-kind="' + k[0] + '" aria-pressed="' + (k[0] === logKind) + '">' + k[1] + ' <span class="num">' + (k[0] === 'all' ? T.all : T[k[0]]) + '</span></button>'; }).join('') + '</div>';
    h += shown.length ? '<ul class="rows log-list">' + shown.map(logRow).join('') + '</ul>' + (whole > shown.length ? '<p class="note">The list shows the newest ' + shown.length + ' of ' + whole + ' entries. The totals count all ' + whole + '.' + (shift === '7 days' ? ' The prototype has entries for one day only.' : '') + '</p>' : '')
      : '<p class="quiet-line">' + (T.all ? 'No entry of this type in this period.' : 'Nothing happened in this period. An entry appears when an assignment is completed, a decision is settled, a request gets its reply, or an agent starts or stops.') + '</p>';
    h += '<p class="note">Every entry takes its time from one source: the time of an event, the start or end of a session, or the journal of the ledger. One event gives one entry, also when the page reads it twice.</p></section>';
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
    var f = $('fresh'), o = D.observed, b = '', bad = ['panes', 'windows', 'quota', 'tokens'].filter(failed);
    var NAMES = { store: 'Agents, queues and deliveries', panes: 'Pane state', windows: 'Context of the agents', quota: 'Quota', tokens: 'Tokens' }, SHORT = { panes: 'pane state', windows: 'context', quota: 'quota', tokens: 'tokens' };
    function src(k) { var x = o[k]; return '<dt>' + NAMES[k] + '</dt><dd' + (x.status !== 'ok' ? ' class="bad"' : '') + '>' + (x.status === 'ok' ? 'read ' + secs(x.age) + ' ago' : (x.status === 'lost' ? 'last read at ' : 'failed at ') + x.at + (x.reason ? ' (' + x.reason + ')' : '') + ' · last good reading is ' + secs(x.age) + ' old') + '</dd>'; }
    $('sources').innerHTML = '<h2 class="plate">What the page reads</h2><dl>' + ['store', 'panes', 'windows', 'quota', 'tokens'].map(src).join('') + '</dl><p class="note">Each source has its own age. One failed source does not hide the others.</p>';
    var txt;
    if (!actionsOn()) {
      f.className = 'fresh warn'; txt = 'Not live · last read ' + o.store.at;
      b = '<div class="banner"><strong>Not live since ' + o.store.at + '.</strong> <span>You can browse the last known state. Actions with an effect are off. They come back with the first fresh snapshot.</span> <button type="button" class="ghost" id="fresh-snap">Prototype: let the first fresh snapshot arrive</button></div>';
    } else if (bad.length) {
      f.className = 'fresh warn'; txt = 'Live in part · ' + bad.length + ' failed';
      b = '<div class="banner quiet"><strong>' + plural(bad.length, 'source') + ' not readable:</strong> <span>' + bad.map(function (k) { return SHORT[k]; }).join(', ') + '. The rest is live.' + (panesFailed() ? ' <a href="#needs">What is missing</a>' : '') + '</span></div>';
    } else { f.className = 'fresh'; txt = 'Live · read ' + o.store.age + ' s ago'; }
    /* Write the strip and the banner only when their text changes. */
    if (f.getAttribute('data-t') !== txt) { f.setAttribute('data-t', txt); f.innerHTML = '<span class="lamp" aria-hidden="true"></span><span>' + txt + '</span>'; }
    if ($('banner').getAttribute('data-t') !== b) { $('banner').setAttribute('data-t', b); $('banner').innerHTML = b; }
    document.body.classList.toggle('stale-data', !actionsOn());
  }
  var TITLES = { plant: 'Plant', needs: 'Needs you', capacity: 'Capacity', shift: 'Shift activity' };
  function render(keep) {
    var r = route(), main = $('main'), ae = document.activeElement, key = ae && main.contains(ae) ? keyOf(ae) : null, y = window.scrollY, open = [];
    Array.prototype.forEach.call(main.querySelectorAll('details[open][data-k]'), function (d) { open.push(d.getAttribute('data-k')); });
    if (r[0] === 'needs') { if (r[1]) { selNeed = r[1]; } } else { selNeed = null; }
    frame(r[0]);
    main.innerHTML = r[0] === 'plant' ? plant() : r[0] === 'needs' ? needsScreen() : r[0] === 'capacity' ? capacity() : r[0] === 'shift' ? shiftScreen() : r[0] === 'line' ? lineScreen(r[1]) : stationScreen(r[1]);
    document.title = (TITLES[r[0]] || (r[0] === 'line' ? 'Line ' + lname(r[1]) : r[1])) + ' · control room (prototype)';
    censusCheck();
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
    if ((el = t.closest('[data-shift]'))) { shift = el.getAttribute('data-shift'); render(true); return; }
    if ((el = t.closest('[data-kind]'))) { logKind = el.getAttribute('data-kind'); render(true); return; }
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
    ['store', 'panes', 'windows', 'quota', 'tokens'].forEach(function (k, i) { D.observed[k] = { age: 2 + 3 * i, status: 'ok' }; });
    D.live = { connected: true, streamEpoch: D.live.streamEpoch, snapshotEpoch: D.live.streamEpoch };
    render(true); $('fresh').focus();
  }
  function setState(s) { stateName = s; D = window.SFU.build(s); broken = false; if (dlg) { closeDialog(true); } render(true); }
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
  window.SFUbreak = function () { D.stations.push(JSON.parse(JSON.stringify(D.stations[0]))); broken = true; render(true); return window.SFUcensus; };
  stateName = first; D = window.SFU.build(first);
  go();
})();
