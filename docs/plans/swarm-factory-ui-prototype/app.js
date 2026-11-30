/* Prototype of the swarm view as a factory control room. Static: no network
   request, no build step, invented data from data.js. Screens are chosen by
   the address fragment: #plant, #needs, #capacity, #log, #line-NAME,
   #station-agent-N. */
(function () {
  'use strict';

  var D = null, stateName = 'normal', selNeed = null, logKind = 'all', shift = '8 hours';
  var ORDER = ['needs', 'stalled', 'working', 'finished', 'idle'];
  var WORD = { needs: 'needs you', stalled: 'stalled', working: 'working', finished: 'finished', idle: 'idle' };
  var SRC = { assignment: 'the assignment that it owns', task: 'reported by the agent', prompt: 'first line of your prompt', request: 'the request that it holds',
    message: 'its last message', none: '' };
  var GROUPS = [
    ['answer', 'Answer', 'a question or a decision that only you can give'],
    ['unblock', 'Unblock', 'an agent waits for your turn in its pane'],
    ['look', 'Look at', 'something stopped; you decide whether to step in']];

  function $(id) { return document.getElementById(id); }
  function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) { return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]; }); }
  function age(m) {
    if (m < 1) { return 'now'; }
    if (m < 60) { return m + ' min'; }
    if (m < 1440) { var h = Math.floor(m / 60), r = m % 60; return h + ' h' + (r ? ' ' + (r < 10 ? '0' : '') + r : ''); }
    return Math.floor(m / 1440) + ' d';
  }
  function plural(n, one, many) { return n + ' ' + (n === 1 ? one : (many || one + 's')); }
  function station(id) { for (var i = 0; i < D.stations.length; i++) { if (D.stations[i].id === id) { return D.stations[i]; } } return null; }
  function line(id) { for (var i = 0; i < D.lines.length; i++) { if (D.lines[i].id === id) { return D.lines[i]; } } return null; }
  function ofLine(id) { return D.stations.filter(function (s) { return s.line === id; }); }
  function count(list) { var c = { needs: 0, stalled: 0, working: 0, finished: 0, idle: 0 }; list.forEach(function (s) { c[s.state]++; }); return c; }
  function rank(s) { return ORDER.indexOf(s.state); }
  function sorted(list) { return list.slice().sort(function (a, b) { return rank(a) - rank(b) || a.since - b.since; }); }
  function lost() { return D.observed.store.status === 'lost'; }
  function panesFailed() { return D.observed.panes.status === 'failed'; }

  function mark(s, plain) {
    var t = s.id + ', ' + WORD[s.state] + (s.work.text ? ': ' + s.work.text : '');
    return plain ? '<i class="mk mk-' + s.state + '" aria-hidden="true"></i>'
      : '<a class="mk mk-' + s.state + '" href="#station-' + s.id + '" title="' + esc(t) + '" aria-label="' + esc(t) + '"></a>';
  }
  function pane(s) { var m = /^w(\d+):p(\d+)$/.exec(s.pane); return m ? 'Herdr #' + m[1] + ' · tab ' + m[2] : s.pane; }
  function who(id) { return id === 'you' ? '<b class="amber">you</b>' : '<a class="mono" href="#station-' + id + '">' + id + '</a>'; }
  function ctxCell(s, withNote) {
    if (!s.ctx.known) { return '<span class="ctxbar unk" aria-hidden="true"></span><span class="muted" title="' + esc(s.ctx.reason) + '">not known</span>'; }
    var hot = s.ctx.pct >= 90 && !s.ctx.old;
    return '<span class="ctxbar' + (hot ? ' hot' : '') + '" aria-hidden="true"><i style="width:' + s.ctx.pct + '%"></i></span>' +
      '<span class="num' + (hot ? ' red' : '') + '">' + s.ctx.pct + '%</span>' +
      (s.ctx.old ? '<span class="muted" style="font-size:12px"> · ' + age(s.ctx.measured) + ' old</span>' : '') +
      (withNote && s.ctx.compactions ? '<div class="src">' + plural(s.ctx.compactions, 'compaction') + '</div>' : '');
  }
  function waits() {
    var out = [];
    D.stations.forEach(function (s) { s.waitsOn.forEach(function (w) { out.push({ who: s.id, on: w.id, what: w.what, since: w.since, line: s.line }); }); });
    return out.sort(function (a, b) { return b.since - a.since; });
  }
  /* The shift is a rolling window. The invented log covers one day; the 8-hour shift starts at 06:30. */
  function shiftLog(win) { return (win || '8 hours') === '8 hours' ? D.log.filter(function (e) { return e.t >= D.shiftStart; }) : D.log; }
  /* Most agents waiting first; then what only the owner can give; then the newest. */
  function needsSorted() { return D.needs.slice().sort(function (a, b) { return b.waiters.length - a.waiters.length || GORDER[a.group] - GORDER[b.group] || a.age - b.age; }); }
  /* The four places on Plant. Rows of one "look at" type that nobody waits behind share one place. */
  function plantSlots(ns) {
    var out = [], seen = {};
    ns.forEach(function (n) {
      if (n.group !== 'look' || n.waiters.length) { out.push(n); return; }
      if (seen[n.kind]) { seen[n.kind].count++; seen[n.kind].age = Math.max(seen[n.kind].age, n.age); return; }
      var c = JSON.parse(JSON.stringify(n)); c.count = 1; c.one = n; seen[n.kind] = c; out.push(c);
    });
    return out.map(function (n) {
      if (!n.count || n.count === 1) { return n.one || n; }
      n.title = n.count + (MANY[n.kind] || ' rows of this type'); n.action = 'Open the ' + n.count; n.many = true; return n;
    });
  }
  function waitersBehind() { var seen = {}; D.needs.forEach(function (n) { n.waiters.forEach(function (w) { seen[w] = 1; }); }); return Object.keys(seen).length; }

  /* ---------- parts ---------- */
  var REDKIND = { 'Stalled': 1, 'Failed': 1, 'Timed out': 1, 'Stopped': 1 };
  var GORDER = { answer: 0, unblock: 1, look: 2 };
  var MANY = { 'Stalled': ' agents are stalled', 'Failed': ' agents have messages that could not be delivered', 'Stopped': ' stopped agents left work in their inbox', 'Timed out': ' waits timed out', 'Checkpoint': ' checkpoints were missed', 'Handoff due': ' roots are due for a handoff' };
  function sev(n) { return REDKIND[n.kind] ? 'red' : 'amber'; }
  function needRow(n, withAction) {
    return '<div class="row need-row' + (selNeed === n.id && !withAction ? ' sel' : '') + '" data-need="' + n.id + '"' + (withAction ? '' : ' tabindex="0" role="button"') + '>' +
      '<span class="kind k-' + sev(n) + '">' + esc(n.kind) + '</span>' +
      '<span class="title clip">' + esc(n.title) + '</span>' +
      (n.many ? '<span class="where clip muted">the oldest</span>' : !withAction ? '<span class="where clip muted">' + n.line + ' · <span class="mono">' + n.station + '</span></span>' : '<span class="where clip muted"><a href="#line-' + n.line + '">' + n.line + '</a> · <a class="mono" href="#station-' + n.station + '">' + n.station + '</a></span>') +
      '<span class="age num">' + age(n.age) + '</span>' +
      '<span class="wait-n">' + (n.waiters.length ? '<b>' + n.waiters.length + '</b> waiting' : '') + '</span>' +
      (withAction ? '<span class="act"><button type="button" data-act="' + esc(n.action) + '" data-need-act="' + n.id + '">' + esc(n.action) + '</button></span>' : '') +
      '</div>';
  }
  function logRow(e, full) {
    var ref = e.ref ? '<a class="ref l-ref" href="#log" data-toast="This opens ' + e.ref + ' in the tracker.">' + e.ref + '</a>' : '<span class="l-ref"></span>';
    return '<div class="row log-row' + (full ? ' full' : '') + '">' +
      '<span class="num muted">' + e.t + '</span>' +
      '<span class="lk lk-' + e.kind + ' l-kind">' + LOGWORD[e.kind] + '</span>' +
      (full ? '<span class="l-where clip"><a href="#line-' + e.line + '">' + e.line + '</a></span><span class="l-st mono muted clip">' + e.station + '</span>' : '') +
      '<span class="l-text clip">' + esc(e.text) + '</span>' + ref + '</div>';
  }
  var LOGWORD = { landed: 'Landed', completed: 'Completed', answered: 'Reply', started: 'Started', stopped: 'Stopped', handoff: 'Handoff', compaction: 'Compaction', you: 'You' };

  /* ---------- plant ---------- */
  function plant() {
    var all = D.stations, c = count(all), total = all.length, h = '';
    var bar = '', legend = '';
    ORDER.forEach(function (k) {
      if (c[k]) { bar += '<i class="seg-' + k + '" style="flex:' + c[k] + ' 1 0" title="' + c[k] + ' ' + WORD[k] + '"></i>'; }
      legend += '<span' + (c[k] ? '' : ' class="zero"') + '><i class="mk mk-' + k + '" aria-hidden="true"></i><b>' + c[k] + '</b> ' + (k === 'needs' ? (c[k] === 1 ? 'needs you' : 'need you') : WORD[k]) + '</span>';
    });
    if (panesFailed()) { legend = '<span><i class="mk mk-working" aria-hidden="true"></i><b>' + c.working + '</b> busy</span><span><i class="mk mk-stalled" aria-hidden="true"></i><b>' + c.stalled + '</b> stalled</span><span><i class="mk mk-idle" aria-hidden="true"></i><b>' + c.idle + '</b> idle</span>'; }
    var ns = needsSorted(), oldest = ns.reduce(function (m, n) { return Math.max(m, n.age); }, 0), behind = waitersBehind();
    var low = null; D.quota.forEach(function (q) { if (q.stale) { return; } q.windows.forEach(function (w) { if (!w.unnamed && (!low || w.left < low.left)) { low = { left: w.left, account: q.account }; } }); });
    var hot = all.filter(function (s) { return s.ctx.known && s.ctx.pct >= 90 && !s.ctx.old; }).length;
    var unk = all.filter(function (s) { return !s.ctx.known; }).length;
    var SL = shiftLog('8 hours');
    var landed = SL.filter(function (e) { return e.kind === 'landed'; }).length;
    var done = SL.filter(function (e) { return e.kind === 'completed'; }).length;
    var replies = SL.filter(function (e) { return e.kind === 'answered'; }).length;
    var quotaBad = D.observed.quota.status === 'failed';

    h += '<section class="band"><div class="now">';
    h += '<div><p class="plate">The plant now <b>' + (total ? plural(total, 'agent') + ' online in ' + plural(D.lines.length, 'line') : 'no agent online') + '</b></p>';
    if (total) {
      h += '<div class="statebar" role="img" aria-label="Agents by state">' + bar + '</div><div class="legend">' + legend + '</div>';
      if (panesFailed()) { h += '<p class="note">Pane state is not readable. Each agent is shown as it reported itself: busy or idle. An agent that waits for your turn, or that has finished, looks idle here.</p>'; }
    } else {
      h += '<div class="statebar" role="img" aria-label="No agent online"><i class="seg-unknown" style="flex:1"></i></div><p class="note">No agent is online. The last one stopped at 03:40. Rows that need you and the log of the shift are still below.</p>';
    }
    h += '</div>';
    h += '<a class="tile' + (ns.length ? ' alarm' : '') + '" href="#needs"><p class="plate">Needs you</p><span class="big">' + ns.length + '</span><p>' +
      (ns.length ? 'oldest ' + age(oldest) + (behind ? ' · ' + plural(behind, 'agent') + (behind === 1 ? ' waits' : ' wait') + ' behind' : '') : 'nothing waits on you') + '</p></a>';
    h += '<a class="tile" href="#capacity"><p class="plate">Capacity</p>' +
      (quotaBad ? '<span class="big muted">?<small>quota not readable</small></span>' : '<span class="big' + (low && low.left < 15 ? ' amber' : '') + '">' + (low ? low.left + '%' : '–') + '<small>left on ' + (low ? low.account : '') + '</small></span>') +
      '<p>' + (hot ? '<span class="red">' + plural(hot, 'agent') + ' low on context room</span>' : 'no agent low on context room') + (unk ? ' · ' + unk + ' not known' : '') + '</p></a>';
    h += '<a class="tile" href="#log"><p class="plate">Landed this shift</p><span class="big">' + landed + '</span><p>' + done + ' completed · ' + plural(replies, 'reply', 'replies') + ' in the last 8 hours</p></a>';
    h += '</div></section>';

    h += '<section class="band"><p class="plate">Needs you' + (ns.length > 4 ? '<a class="more" href="#needs">All ' + ns.length + '</a>' : '') + '</p>';
    if (ns.length) { h += '<div class="rows plant-needs">' + plantSlots(ns).slice(0, 4).map(function (n) { return needRow(n, true); }).join('') + '</div>'; }
    else { h += '<p class="quiet-line">Nothing needs you.</p>'; }
    h += '</section>';

    h += '<section class="band"><p class="plate">Lines</p>';
    if (!D.lines.length) { h += '<p class="quiet-line">No line has an agent online.</p>'; }
    else {
      h += '<div class="thead line-grid"><span>Line</span><span>Agents</span><span>Now</span><span>Queue</span><span>Least context room</span><span>Last</span></div><div class="rows">';
      var rowsL = D.lines.map(function (l) {
        var st = ofLine(l.id), cc = count(st), nr = D.needs.filter(function (n) { return n.line === l.id; }).length;
        return { l: l, st: st, c: cc, score: (cc.needs + cc.stalled + nr) * 1000 + cc.working * 10 + st.length };
      }).sort(function (a, b) { return b.score - a.score; });
      /* A quiet line: every agent is idle, none is low on context room, nothing waits, no row needs the owner. */
      rowsL.forEach(function (r) {
        var pendq = 0; r.st.forEach(function (s) { pendq += s.queue.pending; });
        r.quiet = r.c.idle === r.st.length && !pendq && !D.needs.some(function (n) { return n.line === r.l.id; }) &&
          !r.st.some(function (s) { return s.ctx.known && s.ctx.pct >= 90 && !s.ctx.old; });
      });
      var quiet = rowsL.filter(function (r) { return r.quiet; });
      if (quiet.length < 3) { quiet = []; }
      rowsL.forEach(function (r) {
        if (quiet.indexOf(r) >= 0) { return; }
        var l = r.l, st = sorted(r.st), cc = r.c, off = D.offline[l.id] || 0;
        var pend = 0, old = 0; st.forEach(function (s) { pend += s.queue.pending; old = Math.max(old, s.queue.oldest); });
        var worst = null; st.forEach(function (s) { if (s.ctx.known && (!worst || s.ctx.pct > worst.ctx.pct)) { worst = s; } });
        var last = ''; for (var i = 0; i < D.log.length; i++) { if (D.log[i].line === l.id) { last = D.log[i].t; break; } }
        var now = [];
        if (st.length) { now.push('<b>' + cc.working + '</b> of ' + st.length + (panesFailed() ? ' busy' : ' working')); }
        if (cc.needs) { now.push('<span class="amber"><b>' + cc.needs + '</b> ' + (cc.needs === 1 ? 'needs you' : 'need you') + '</span>'); }
        if (cc.stalled) { now.push('<span class="red"><b>' + cc.stalled + '</b> stalled</span>'); }
        if (!st.length) { now.push('<span class="muted">no agent online</span>'); }
        h += '<div class="row line-grid line-row">' +
          '<span class="c-name clip"><a class="name" href="#line-' + l.id + '" title="' + esc(l.purpose || 'Agents of the project ' + l.id + ' that are in no campaign') + '">' + l.id + '</a>' + (l.kind === 'project' ? '<span class="tag" title="Agents of this project that are in no campaign">project</span>' : '') + '</span>' +
          '<span class="c-marks marks">' + st.map(function (s) { return mark(s); }).join('') + (off ? '<span class="muted" style="font-size:12px;margin-left:' + (st.length ? 6 : 0) + 'px">' + (st.length ? '+' : '') + off + ' offline</span>' : '') + '</span>' +
          '<span class="c-now counts">' + now.join(' · ') + '</span>' +
          '<span class="c-queue counts">' + (pend ? '<b>' + pend + '</b> waiting · ' + age(old) : '<span class="muted">none</span>') + '</span>' +
          '<span class="c-ctx">' + (worst ? ctxCell(worst) + ' <a class="mono muted" style="font-size:12px" href="#station-' + worst.id + '">' + worst.id.replace('agent-', '') + '</a>' : '<span class="muted">not known</span>') + '</span>' +
          '<span class="c-last num muted">' + (last || '–') + '</span></div>';
      });
      h += '</div>';
      if (quiet.length) {
        var qa = 0; quiet.forEach(function (r) { qa += r.st.length; });
        var qz = quiet.filter(function (r) { return !r.st.length; }).length;
        h += '<div class="quiet-lines"><p class="plate">Idle lines <b>' + quiet.length + ' lines' + (qa ? ' · ' + plural(qa, 'agent') + ', all idle' : '') + (qz ? ' · ' + qz + ' with no agent online' : '') + '</b></p><div class="ql">' +
          quiet.sort(function (a, b) { return b.st.length - a.st.length; }).map(function (r) {
            var off = D.offline[r.l.id] || 0;
            return '<span class="qitem"><a class="name" href="#line-' + r.l.id + '">' + r.l.id + '</a><span class="marks">' + r.st.slice(0, 30).map(function (s) { return mark(s); }).join('') + '</span><span class="num muted">' + (r.st.length ? r.st.length : off + ' offline') + '</span></span>';
          }).join('') + '</div></div>';
      }
    }
    h += '</section>';

    var ws = waits().slice(0, 6);
    h += '<section class="band cols"><div><p class="plate">Shift log<a class="more" href="#log">Whole log</a></p>' +
      (SL.length ? '<div class="rows plant-log">' + SL.slice(0, 7).map(function (e) { return logRow(e, false); }).join('') + '</div>' : '<p class="quiet-line">Nothing happened in the last 8 hours.</p>') + '</div>';
    h += '<div><p class="plate">Longest waits</p>' + (ws.length ? '<div class="rows plant-waits">' + ws.map(pairRow).join('') + '</div>' : '<p class="quiet-line">No agent waits on another.</p>') + '</div></section>';
    return h;
  }
  function pairRow(w) {
    return '<div class="pair"><span>' + who(w.who) + '</span><span class="muted" aria-label="waits on">→</span><span>' + who(w.on) + '</span><span class="p-what muted clip">for ' + esc(w.what) + '</span><span class="p-age num">' + age(w.since) + '</span></div>';
  }

  /* ---------- line ---------- */
  function lineScreen(id) {
    var l = line(id); if (!l) { return notFound('line ' + id); }
    var st = sorted(ofLine(id)), cc = count(st), off = D.offline[id] || 0, h = '';
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / line</p><div class="head"><h1>' + l.id + '</h1>' +
      '<span class="tag" style="margin:0">' + (l.kind === 'campaign' ? 'campaign' : 'project, no campaign') + '</span>' +
      '<span class="muted">' + plural(st.length, 'agent') + ' online' + (off ? ', ' + off + ' offline' : '') + (l.root ? ' · root ' + '<a class="mono" href="#station-' + l.root + '">' + l.root + '</a> · started ' + l.started + ' h ago' : '') + '</span></div>' +
      (l.purpose ? '<p class="note" style="color:var(--ink-2)">' + esc(l.purpose) + '</p>' : '') + '</section>';

    if (l.kind === 'campaign') {
      var f = l.flow, stages = [['planned', 'Planned'], ['dispatched', 'Dispatched'], ['in_progress', 'In progress'], ['review', 'Review'], ['completed', 'Completed']];
      h += '<section class="band flowwrap"><div><p class="plate">Flow of the line <b>assignments by status</b></p><div class="flow">' +
        stages.map(function (s) { return '<div class="stage' + (f[s[0]] ? '' : ' zero') + '"><b>' + f[s[0]] + '</b><span>' + s[1] + '</span></div>'; }).join('') + '</div></div>';
      h += '<div><p class="plate">Gates <b>' + (l.gates.length ? l.gates.length + ' open' : 'none open') + '</b></p>' +
        (l.gates.length ? l.gates.map(function (g) {
          return '<div class="gate"><span class="kind' + (g.owner === 'you' ? ' k-amber' : '') + '">' + g.kind + '</span><span>' + esc(g.text) + '</span><span class="muted num">' + (g.owner === 'you' ? '<b class="amber">waits for you</b> · ' : '') + (g.due || age(g.age)) + '</span></div>';
        }).join('') : '<p class="quiet-line">No decision, blocker, hold or checkpoint is open.</p>') + '</div></section>';
    } else {
      h += '<section class="band"><p class="note">These agents work in the project ' + l.id + ' and are in no campaign. Cairn has no assignments, gates or roles for them, so this screen shows the agents and their messages only.</p></section>';
    }

    h += '<section class="band"><p class="plate">Agents <b>' + ORDER.filter(function (k) { return cc[k]; }).map(function (k) { return cc[k] + ' ' + WORD[k]; }).join(' · ') + '</b></p>';
    if (st.length) {
      h += '<div class="thead st-grid"><span>State</span><span>Agent</span><span>Works on</span><span>Holds and queue</span><span>Waits on</span><span>Context room</span></div><div class="rows">' + st.map(stationRow).join('') + '</div>';
    } else { h += '<p class="quiet-line">No agent of this line is online.</p>'; }
    if (off) { h += '<details class="fold"><summary>' + plural(off, 'agent') + ' of this line ' + (off === 1 ? 'is' : 'are') + ' not online</summary><p class="note">Each one is listed with its role, its last state and when it stopped.</p></details>'; }
    h += '</section>';

    var ws = waits().filter(function (w) { return w.line === id; }), ms = D.messages.filter(function (m) { return m.line === id; });
    h += '<section class="band cols"><div><p class="plate">Messages <b>newest first</b></p>' +
      (ms.length ? '<div class="pane">' + ms.map(msgRow).join('') + '</div>' : '<p class="quiet-line">No message in the last 8 hours.</p>') + '</div>';
    h += '<div><p class="plate">Who waits on whom</p>' + (ws.length ? '<div class="rows">' + ws.map(pairRow).join('') + '</div>' : '<p class="quiet-line">No agent of this line waits on another.</p>') + '</div></section>';
    return h;
  }
  function stationRow(s) {
    var holds = [];
    if (s.holds.length) { holds.push('holds ' + plural(s.holds.length, 'request') + ' · ' + age(s.holds[0].age)); }
    if (s.queue.pending) { holds.push('<b class="num">' + s.queue.pending + '</b> waiting · ' + age(s.queue.oldest)); }
    return '<div class="row st-grid st-row">' +
      '<span class="c-state state s-' + s.state + '">' + mark(s, true) + (s.selfReported && s.state === 'working' ? 'busy' : WORD[s.state]) + ' <span class="muted num" style="font-weight:400">' + age(s.since) + '</span></span>' +
      '<span class="c-agent"><a class="label" href="#station-' + s.id + '">' + s.id + '</a>' + (s.role ? '<div class="role clip">' + esc(s.role) + '</div>' : '') + '</span>' +
      '<span class="c-work clip">' + (s.work.text ? esc(s.work.text) + '<div class="src">' + SRC[s.work.src] + '</div>' : '<span class="muted">nothing reported</span>') + '</span>' +
      '<span class="c-holds counts">' + holds.join('<br>') + '</span>' +
      '<span class="c-waits counts">' + s.waitsOn.map(function (w) { return '→ ' + who(w.id) + ' <span class="muted num">' + age(w.since) + '</span>'; }).join('<br>') + '</span>' +
      '<span class="c-ctx">' + ctxCell(s, true) + '</span></div>';
  }
  function msgRow(m) {
    return '<div class="msg"><span class="num muted">' + m.t + '</span><span class="clip">' + who(m.from) + ' <span class="muted">→</span> ' + who(m.to) + ' <span class="muted">' + m.kind + '</span></span>' +
      '<span class="m-text clip">' + esc(m.text) + '</span><span class="m-state ' + (m.state === 'failed' ? 'red' : m.state === 'waits for you' ? 'amber' : 'muted') + '">' + m.state + '</span></div>';
  }

  /* ---------- station ---------- */
  function stationScreen(id) {
    var s = station(id); if (!s) { return notFound(id + ' is not online'); }
    var l = line(s.line), h = '', by = waits().filter(function (w) { return w.on === id; });
    var ms = D.messages.filter(function (m) { return m.from === id || m.to === id; });
    h += '<section class="band"><p class="crumb"><a href="#plant">Plant</a> / <a href="#line-' + s.line + '">' + s.line + '</a> / agent</p><div class="head"><h1 class="mono">' + s.id + '</h1>' +
      '<span class="state s-' + s.state + '">' + mark(s, true) + (s.selfReported && s.state === 'working' ? 'busy' : WORD[s.state]) + ' for ' + age(s.since) + '</span>' + (s.role ? '<span class="muted">' + esc(s.role) + '</span>' : '') + '</div>' +
      (s.selfReported ? '<p class="note">Pane state is not readable since ' + D.observed.panes.at + '. This state is what the agent reported itself.</p>' : '') + '</section>';
    h += '<section class="band two"><div>';
    h += '<div class="block"><p class="plate">Works on</p>' + (s.work.text ? '<p class="worktext">' + esc(s.work.text) + '</p><p class="note">' + SRC[s.work.src] + (s.tracker ? ' · <a class="ref" href="#station-' + s.id + '" data-toast="This opens ' + s.tracker + ' in the tracker.">' + s.tracker + '</a>' : '') + '</p>'
      : '<p class="quiet-line">Nothing reported. The agent gave no task text, holds no request, has sent no message, and no prompt line can be read for its harness.</p>') + '</div>';
    h += '<div class="block"><p class="plate">Holds</p>' + (s.holds.length ? s.holds.map(function (x) { return '<div class="gate"><span class="kind">Request</span><span>' + esc(x.what) + '</span><span class="num muted">' + age(x.age) + '</span></div>'; }).join('') : '<p class="quiet-line">It holds nothing.</p>') + '</div>';
    h += '<div class="block"><p class="plate">Queue</p>' + (s.queue.pending ? '<p class="quiet-line"><b class="num">' + s.queue.pending + '</b> ' + (s.queue.pending === 1 ? 'message waits' : 'messages wait') + ' for this agent. The oldest has waited ' + age(s.queue.oldest) + '.</p>' : '<p class="quiet-line">Nothing waits for this agent.</p>') + '</div>';
    h += '<div class="block"><p class="plate">Waits</p>' +
      (s.waitsOn.length ? '<p class="sublabel">It waits on</p>' + s.waitsOn.map(function (w) { return pairRow({ who: s.id, on: w.id, what: w.what, since: w.since }); }).join('') : '') +
      (by.length ? '<p class="sublabel">Waiting on it</p>' + by.map(pairRow).join('') : '') +
      (!s.waitsOn.length && !by.length ? '<p class="quiet-line">It waits on nobody, and nobody waits on it.</p>' : '') + '</div>';
    h += '<div class="block"><p class="plate">Messages</p>' + (ms.length ? ms.map(msgRow).join('') : '<p class="quiet-line">No message in the last 8 hours.</p>') + '</div>';
    h += '</div><div>';
    h += '<div class="block"><p class="plate">Context room</p>';
    if (s.ctx.known) {
      var hot = s.ctx.pct >= 90 && !s.ctx.old;
      h += '<span class="big' + (hot ? ' red' : '') + '">' + s.ctx.pct + '%<small>of its window is used</small></span><div class="gauge' + (hot ? ' hot' : '') + '" role="img" aria-label="' + s.ctx.pct + ' percent used, the mark is at 90 percent"><i style="width:' + s.ctx.pct + '%"></i></div>' +
        '<p class="note">' + s.ctx.used + 'k of ' + (s.ctx.window >= 1000 ? '1M' : s.ctx.window + 'k') + ' tokens · ' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + ' · measured ' + age(s.ctx.measured) + ' ago' + (s.ctx.old ? '. The agent has been idle since, so this is not counted as an alarm.' : '') + '</p>';
    } else { h += '<span class="big muted">?<small>not known</small></span><p class="note">' + esc(s.ctx.reason) + '.</p>'; }
    h += '</div>';
    h += '<div class="block"><p class="plate">Agent</p><dl class="kv"><dt>Line</dt><dd><a href="#line-' + s.line + '">' + s.line + '</a>' + (l && l.kind === 'project' ? ' (project, no campaign)' : '') + '</dd>' +
      (s.role ? '<dt>Role</dt><dd>' + esc(s.role) + '</dd>' : '') + '<dt>Harness</dt><dd>' + s.harness + ' · ' + s.model + '</dd><dt>Subscription</dt><dd><a href="#capacity">' + s.account + '</a></dd>' +
      '<dt>Pane</dt><dd>' + (panesFailed() ? '<span class="muted">not readable</span>' : pane(s)) + '</dd><dt>Online for</dt><dd>' + s.started + ' h</dd></dl>' +
      '<div class="actions"><button type="button" data-act="Write to ' + s.id + '"' + (l && l.kind === 'project' ? ' data-note="project"' : '') + '>Write to ' + s.id + '</button>' +
      (panesFailed() ? '' : '<button type="button" class="ghost" data-act="Show in Herdr">Show in Herdr</button>') + '</div></div>';
    h += '</div></section>';
    return h;
  }

  /* ---------- needs you ---------- */
  function needsScreen() {
    var ns = needsSorted(), behind = waitersBehind(), h = '';
    h += '<section class="band"><div class="head"><h1>' + (ns.length ? ns.length + (ns.length === 1 ? ' row needs you' : ' rows need you') : 'Nothing needs you') + '</h1><span class="muted">' +
      (ns.length ? (behind ? plural(behind, 'agent') + (behind === 1 ? ' waits' : ' wait') + ' behind them. ' : '') + 'Most agents waiting first, then the newest.' : 'A row appears here when an agent asks you something, waits for your turn, or stops.') + '</span></div>' +
      (panesFailed() ? '<p class="note"><b class="amber">Rows of the type "Your turn" are missing.</b> Pane state is not readable since ' + D.observed.panes.at + ', so the page cannot tell which agents wait for you in a pane.</p>' : '') + '</section>';
    h += '<section class="band split"><div class="need-list">';
    GROUPS.forEach(function (g) {
      var rows = ns.filter(function (n) { return n.group === g[0]; });
      if (!rows.length) { return; }
      h += '<p class="group-h">' + g[1] + ' <b class="num">' + rows.length + '</b><span>' + g[2] + '</span></p><div class="rows">' + rows.map(function (n) { return needRow(n, false); }).join('') + '</div>';
    });
    if (D.oldNeeds) {
      h += '<details class="fold" style="margin-top:14px"><summary><b class="num">' + D.oldNeeds + '</b> standing rows: older than 24 hours, and no agent waits behind them</summary><p class="note">43 stopped agents that left work · 15 sent to you · 2 failed or stalled. The oldest is 73 days old. They are not counted above and they raise no colour.</p><div class="actions"><button type="button" class="ghost" data-act="Go through the old rows">Go through them</button></div></details>';
    }
    h += '</div><aside class="detail" id="detail" aria-label="The selected row">' + detail(ns) + '</aside></section>';
    return h;
  }
  function detail(ns) {
    var n = null; ns.forEach(function (x) { if (x.id === selNeed) { n = x; } });
    if (!n) { n = ns[0]; }
    if (!n) { return '<p class="quiet-line">Nothing is selected.</p>'; }
    return '<span class="kind k-' + sev(n) + '">' + esc(n.kind) + '</span><h2>' + esc(n.title) + '</h2>' +
      '<p><a href="#line-' + n.line + '">' + n.line + '</a> · <a class="mono" href="#station-' + n.station + '">' + n.station + '</a> · for ' + age(n.age) + '</p><p>' + esc(n.detail) + '</p>' +
      (n.waiters.length ? '<p>' + (n.waiters.length === 1 ? 'Waits behind it: ' : 'Wait behind it: ') + n.waiters.map(who).join(', ') + '</p>' : '<p>No agent has a registered wait on this row.</p>') +
      '<div class="actions"><button type="button" data-act="' + esc(n.action) + '">' + esc(n.action) + '</button><button type="button" class="ghost" data-act="' + esc(n.second) + '" data-station="' + n.station + '" data-line="' + n.line + '">' + esc(n.second) + '</button></div>';
  }

  /* ---------- capacity ---------- */
  function capacity() {
    var h = '', all = D.stations, qbad = D.observed.quota.status === 'failed';
    h += '<section class="band"><div class="head"><h1>Capacity</h1><span class="muted">What is left to work with: quota, context room and idle agents.</span></div></section>';
    h += '<section class="band"><p class="plate">Quota of each subscription <b>cost is quota used; Cairn knows no prices</b></p>';
    if (qbad) { h += '<p class="note"><b class="amber">Quota is not readable since ' + D.observed.quota.at + '.</b> ' + esc(D.observed.quota.error) + '. The bars show nothing rather than an old figure.</p>'; }
    h += '<div class="rows">';
    D.quota.forEach(function (q) {
      h += '<div class="q-row"><span><span class="acct">' + q.account + '</span><div class="src">' + q.harness + ' · ' + plural(q.agents, 'agent') + ' online</div></span><span class="q-wins">';
      q.windows.forEach(function (w) {
        var used = 100 - w.left, fast = w.elapsed !== null && w.elapsed > 10 && used / w.elapsed > 1.15;
        if (qbad || q.stale) {
          h += '<div class="q-win"><span>' + esc(w.name) + '</span><div class="q-bar unk" role="img" aria-label="not known"></div><span class="muted">' + (q.stale ? 'last reading ' + w.left + '% left, 8 days old' : 'not known') + '</span></div>';
        } else {
          h += '<div class="q-win"><span' + (w.unnamed ? ' class="muted"' : '') + '>' + esc(w.name) + '</span><div class="q-bar' + (w.low ? ' low' : '') + '" role="img" aria-label="' + used + ' percent used"><i style="width:' + used + '%"></i>' + (w.elapsed !== null ? '<span class="pace" style="left:' + w.elapsed + '%" title="Share of the window that has passed"></span>' : '') + '</div>' +
            '<span><b class="num' + (w.low ? ' amber' : '') + '">' + w.left + '%</b> left · resets ' + w.resets + (fast ? '<div class="src' + (w.low ? ' amber' : '') + '">used faster than the window passes</div>' : '') + '</span></div>';
        }
      });
      h += '</span><span class="muted" style="font-size:12px">' + (q.stale ? '<b class="amber">not read for 8 days</b>' : qbad ? 'no reading' : 'read ' + q.age + ' min ago') + '</span></div>';
    });
    h += '</div><p class="note">The dark part of a bar is what is used. The tick is the share of the window that has passed: a bar that is past its tick is used faster than the time goes.</p></section>';

    var bmax = D.burn.parts.reduce(function (m, p) { return Math.max(m, p[1]); }, 1);
    h += '<section class="band"><p class="plate">Tokens in the last 24 hours <b>' + (qbad ? 'not readable' : D.burn.total + ' million') + '</b></p>' +
      (qbad ? '<p class="quiet-line">The usage service did not answer.</p>' : D.burn.parts.map(function (p) { return '<div class="burn"><span>' + p[0] + '</span><div class="q-bar" role="img" aria-label="' + p[1] + ' million tokens"><i style="width:' + Math.round(100 * p[1] / bmax) + '%"></i></div><span class="num">' + p[1] + ' M</span></div>'; }).join('')) +
      '<div class="actions"><button type="button" class="ghost" data-act="Open the usage page">Open the usage page</button></div></section>';
    var known = all.filter(function (s) { return s.ctx.known; }), unk = all.filter(function (s) { return !s.ctx.known; });
    var stale90 = known.filter(function (s) { return s.ctx.pct >= 90 && s.ctx.old; });
    var hot = known.filter(function (s) { return s.ctx.pct >= 90 && !s.ctx.old; }).sort(function (a, b) { return b.ctx.pct - a.ctx.pct; });
    h += '<section class="band"><p class="plate">Context room <b>' + (all.length ? hot.length + ' at 90% or more · ' + unk.length + ' not known · ' + known.length + ' measured' : 'no agent online') + '</b></p>';
    if (all.length) {
      var cols = []; for (var i = 0; i < 20; i++) { cols.push([]); }
      known.forEach(function (s) { cols[Math.min(19, Math.floor(s.ctx.pct / 5))].push(s); });
      h += '<div class="dotplot" role="img" aria-label="Each mark is one agent, placed by the share of its context window that is used">' + cols.map(function (c, i) {
        return '<div class="col' + (i >= 18 ? ' hot' : '') + '">' + sorted(c).slice(0, 13).map(function (s) { return mark(s); }).join('') + '</div>';
      }).join('') + '</div><div class="axis">' + cols.map(function (c, i) { return '<span>' + (i % 2 === 0 ? i * 5 : '') + '</span>'; }).join('') + '</div>' +
        '<p class="note">Each mark is one agent, placed by how full its window is, in steps of 5%. The shaded part is 90% and more.</p>';
      if (hot.length) {
        h += '<div class="rows" style="margin-top:10px">' + hot.map(function (s) {
          return '<div class="row hot-row"><a class="mono" style="font-weight:600" href="#station-' + s.id + '">' + s.id + '</a><a href="#line-' + s.line + '">' + s.line + '</a><span>' + ctxCell(s) + '</span><span class="muted clip">' + (s.ctx.compactions ? plural(s.ctx.compactions, 'compaction') : 'no compaction') + ' · ' + s.ctx.used + 'k of ' + (s.ctx.window >= 1000 ? '1M' : s.ctx.window + 'k') + '</span><span class="state s-' + s.state + '">' + mark(s, true) + WORD[s.state] + '</span></div>';
        }).join('') + '</div>';
      }
      if (stale90.length) { h += '<p class="note">' + plural(stale90.length, 'more agent') + ' ' + (stale90.length === 1 ? 'is' : 'are') + ' at 90% or more by a measurement older than 24 hours: ' + stale90.map(function (s) { return who(s.id); }).join(', ') + '. An idle agent with an old measurement is not an alarm.</p>'; }
      if (unk.length) {
        var reasons = {}; unk.forEach(function (s) { reasons[s.ctx.reason] = (reasons[s.ctx.reason] || 0) + 1; });
        h += '<p class="note"><b>' + plural(unk.length, 'agent') + ' cannot be measured.</b> ' + Object.keys(reasons).map(function (r) { return esc(r) + ' (' + reasons[r] + ')'; }).join('. ') + '. They are not counted as fine.</p>';
      }
    } else { h += '<p class="quiet-line">No agent is online, so there is no context room to show.</p>'; }
    h += '</section>';

    h += '<section class="band"><p class="plate">Hands <b>' + (all.length ? count(all).idle + ' idle agents' : 'no agent online') + '</b></p>';
    if (all.length) {
      var groups = {}; all.forEach(function (s) { var k = s.harness + ' · ' + s.model; (groups[k] = groups[k] || []).push(s); });
      h += '<div class="thead hands"><span>Harness and model</span><span></span><span>' + (panesFailed() ? 'Busy' : 'Working') + '</span><span>Needs you</span><span>Stalled</span><span>Finished</span><span>Idle</span></div><div class="rows">' +
        Object.keys(groups).sort(function (a, b) { return groups[b].length - groups[a].length; }).map(function (k) {
          var c = count(groups[k]);
          return '<div class="row hands"><span><b>' + k + '</b> <span class="muted num">' + groups[k].length + '</span></span><span class="hbar">' + ORDER.map(function (o) { return c[o] ? '<i class="seg-' + o + '" style="flex:' + c[o] + ' 1 0"></i>' : ''; }).join('') + '</span>' +
            '<span class="num">' + c.working + '</span><span class="num' + (c.needs ? ' amber' : ' muted') + '">' + (panesFailed() ? '?' : c.needs) + '</span><span class="num' + (c.stalled ? ' red' : ' muted') + '">' + c.stalled + '</span><span class="num muted">' + (panesFailed() ? '?' : c.finished) + '</span><span class="num">' + c.idle + '</span></div>';
        }).join('') + '</div>';
    } else { h += '<p class="quiet-line">No agent is online.</p>'; }
    h += '</section>';
    return h;
  }

  /* ---------- shift log ---------- */
  function logScreen() {
    var h = '', kinds = [['all', 'All'], ['landed', 'Landed'], ['completed', 'Completed'], ['answered', 'Replies'], ['life', 'Started and stopped'], ['other', 'Other']];
    function is(e, k) { return k === 'all' || e.kind === k || (k === 'life' && (e.kind === 'started' || e.kind === 'stopped')) || (k === 'other' && ['handoff', 'compaction', 'you'].indexOf(e.kind) >= 0); }
    var L = shiftLog(shift);
    function n(k) { return L.filter(function (e) { return is(e, k); }).length; }
    h += '<section class="band"><div class="head"><h1>Shift log</h1><span class="muted">the last</span><span class="chips" role="group" aria-label="Length of the shift">' + ['8 hours', '24 hours', '7 days'].map(function (s) { return '<button type="button" class="chip" data-shift="' + s + '" aria-pressed="' + (s === shift) + '">' + s + '</button>'; }).join('') + '</span></div>' +
      '<div class="tally"><div><b>' + n('landed') + '</b><span>landed on trunk</span></div><div><b>' + n('completed') + '</b><span>assignments completed</span></div><div><b>' + n('answered') + '</b><span>replies</span></div><div><b>' + L.filter(function (e) { return e.kind === 'started'; }).length + '</b><span>started</span></div><div><b>' + L.filter(function (e) { return e.kind === 'stopped'; }).length + '</b><span>stopped</span></div></div>' +
      (shift === '7 days' ? '<p class="note">The prototype has entries for one day only. This window shows the same entries as 24 hours.</p>' : '') + '</section>';
    h += '<section class="band"><div class="chips" role="group" aria-label="Type of entry" style="margin-bottom:10px">' + kinds.map(function (k) { return '<button type="button" class="chip" data-kind="' + k[0] + '" aria-pressed="' + (k[0] === logKind) + '">' + k[1] + ' <span class="num">' + n(k[0]) + '</span></button>'; }).join('') + '</div>';
    var rows = L.filter(function (e) { return is(e, logKind); });
    h += rows.length ? '<div class="rows">' + rows.map(function (e) { return logRow(e, true); }).join('') + '</div>' : '<p class="quiet-line">' + (L.length ? 'No entry of this type in this window.' : 'Nothing happened in this window. An entry appears when work lands, an assignment is completed, a request is answered, or an agent starts or stops.') + '</p>';
    h += '</section>';
    return h;
  }

  function notFound(what) { return '<section class="band"><h1>Not here: ' + esc(what) + '</h1><p class="note">It may have stopped, or the address is wrong. <a href="#plant" style="text-decoration:underline">Back to the plant</a></p></section>'; }

  /* ---------- frame ---------- */
  function route() {
    var h = (location.hash || '#plant').slice(1);
    if (h.indexOf('line-') === 0) { return ['line', h.slice(5)]; }
    if (h.indexOf('station-') === 0) { return ['station', h.slice(8)]; }
    if (['plant', 'needs', 'capacity', 'log'].indexOf(h) < 0) { h = 'plant'; }
    return [h, null];
  }
  function frame(screen) {
    var n = D.needs.length, cur = (screen === 'line' || screen === 'station') ? 'plant' : screen;
    var tabs = [['plant', 'Plant', '▦'], ['needs', 'Needs you', '◆'], ['capacity', 'Capacity', '▥'], ['log', 'Shift log', '≡']];
    $('tabs-top').innerHTML = tabs.map(function (t) { return '<a href="#' + t[0] + '"' + (t[0] === cur ? ' aria-current="page"' : '') + '>' + t[1] + (t[0] === 'needs' ? '<span class="badge' + (n ? ' on' : '') + '">' + n + '</span>' : '') + '</a>'; }).join('');
    $('tabs-bottom').innerHTML = tabs.map(function (t) { return '<a href="#' + t[0] + '"' + (t[0] === cur ? ' aria-current="page"' : '') + '><span class="ico">' + (t[0] === 'needs' ? '<span class="badge' + (n ? ' on' : '') + '">' + n + '</span>' : t[2]) + '</span>' + t[1] + '</a>'; }).join('');
    var f = $('fresh'), o = D.observed, b = '';
    function src(name, x, unit) { var bad = x.status !== 'ok'; return '<dt>' + name + '</dt><dd' + (bad ? ' class="bad"' : '') + '>' + (bad ? (x.status === 'lost' ? 'lost at ' : 'failed at ') + x.at : (unit === 'min' ? Math.round(x.age / 60) + ' min ago' : x.age + ' s ago')) + '</dd>'; }
    $('sources').innerHTML = '<p class="plate">What the page reads</p><dl>' + src('Cairn store', o.store) + src('Pane state, from Herdr', o.panes) + src('Context room, from the agents\u2019 records', o.windows) + src('Quota and tokens', o.quota, 'min') + '</dl>';
    if (lost()) {
      f.className = 'fresh warn'; f.innerHTML = '<span class="lamp"></span>Not live · last read ' + o.store.at;
      b = '<div class="banner" role="alert"><strong>The page lost Cairn at ' + o.store.at + '.</strong><span>Everything below is as it was then, ' + age(Math.round(o.store.age / 60)) + ' ago. The page tries again every few seconds. Actions are off until it is live.</span></div>';
    } else if (o.panes.status === 'failed' || o.quota.status === 'failed') {
      var parts = []; if (o.panes.status === 'failed') { parts.push('pane state since ' + o.panes.at); } if (o.quota.status === 'failed') { parts.push('quota since ' + o.quota.at); }
      f.className = 'fresh warn'; f.innerHTML = '<span class="lamp"></span>Live in part · ' + parts.length + ' sources failed';
      b = '<div class="banner quiet" role="status"><strong>Not readable: ' + parts.join(', ') + '.</strong><span>Messages, queues and context room are live. Where a figure depends on a failed source, the page says so.</span></div>';
    } else { f.className = 'fresh'; f.innerHTML = '<span class="lamp"></span>Live · read ' + o.store.age + ' s ago'; }
    $('banner').innerHTML = b;
    document.body.classList.toggle('stale-data', lost());
  }
  function render() {
    var r = route(), html;
    frame(r[0]);
    html = r[0] === 'plant' ? plant() : r[0] === 'needs' ? needsScreen() : r[0] === 'capacity' ? capacity() : r[0] === 'log' ? logScreen() : r[0] === 'line' ? lineScreen(r[1]) : stationScreen(r[1]);
    $('main').innerHTML = html;
    if (lost()) { Array.prototype.forEach.call($('main').querySelectorAll('button[data-act]'), function (b) { b.disabled = true; b.title = 'Off until the page is live again'; }); }
    document.title = ({ plant: 'Plant', needs: 'Needs you', capacity: 'Capacity', log: 'Shift log', line: 'Line ' + r[1], station: r[1] })[r[0]] + ' · control room (prototype)';
    closeSheet();
  }
  function toast(t) { var e = $('toast'); e.textContent = t; e.hidden = false; clearTimeout(toast.t); toast.t = setTimeout(function () { e.hidden = true; }, 4200); }
  function closeSheet() { $('sheet').hidden = true; $('sheet').innerHTML = ''; }
  function act(label, el) {
    if (/^Open the \d+$/.test(label)) { location.hash = '#needs'; return; }
    if (label.indexOf('Open agent-') === 0) { location.hash = '#station-' + label.slice(5); return; }
    if (label === 'Open the line') { location.hash = '#line-' + el.getAttribute('data-line'); return; }
    var what =
      label.indexOf('Answer on the board') === 0 ? 'open the question on the board, where you answer it.' :
      label.indexOf('Show in Herdr') === 0 ? 'bring that pane to the front in Herdr. It needs an owner decision (see the design, section 9).' :
      label.indexOf('Open the usage') === 0 ? 'open the usage page of the host, which has the detail.' :
      label.indexOf('Read and reply') === 0 ? 'show the request with a box for your reply. It needs an owner decision (see the design, section 9).' :
      label.indexOf('Read and acknowledge') === 0 ? 'show the request and mark it as read.' :
      label.indexOf('Write') === 0 ? (el.getAttribute('data-note') === 'project' ? 'open a short form to write to the agent. For an agent in no campaign this needs an owner decision (see the design, section 9).' : 'open a short form. Cairn delivers what you write at the agent’s next turn.') :
      label.indexOf('Go through') === 0 ? 'list the old rows by type, each with its own action.' :
      'open that detail.';
    toast('Prototype: this would ' + what);
  }

  document.addEventListener('click', function (ev) {
    var t = ev.target, el;
    if (t.closest('#fresh')) { var sp = $('sources'); sp.hidden = !sp.hidden; $('fresh').setAttribute('aria-expanded', String(!sp.hidden)); return; }
    if (!t.closest('#sources')) { $('sources').hidden = true; $('fresh').setAttribute('aria-expanded', 'false'); }
    if ((el = t.closest('[data-toast]'))) { ev.preventDefault(); toast(el.getAttribute('data-toast')); return; }
    if ((el = t.closest('button[data-act]'))) { if (!el.disabled) { act(el.getAttribute('data-act'), el); } return; }
    if ((el = t.closest('[data-shift]'))) { shift = el.getAttribute('data-shift'); render(); return; }
    if ((el = t.closest('[data-kind]'))) { logKind = el.getAttribute('data-kind'); render(); return; }
    if (t.closest('[data-close]')) { closeSheet(); return; }
    if (t.closest('a')) { return; }
    if ((el = t.closest('.need-list [data-need]'))) { pick(el.getAttribute('data-need')); }
  });
  document.addEventListener('keydown', function (ev) {
    if (ev.key === 'Escape') { closeSheet(); }
    if ((ev.key === 'Enter' || ev.key === ' ') && ev.target.matches && ev.target.matches('.need-list [data-need]')) { ev.preventDefault(); pick(ev.target.getAttribute('data-need')); }
  });
  function pick(id) {
    selNeed = id;
    var ns = needsSorted();
    Array.prototype.forEach.call(document.querySelectorAll('.need-list [data-need]'), function (r) { r.classList.toggle('sel', r.getAttribute('data-need') === id); });
    if (window.matchMedia('(max-width: 760px)').matches) {
      $('sheet').innerHTML = '<button type="button" class="ghost x" data-close="1" aria-label="Close">Close</button>' + detail(ns);
      $('sheet').hidden = false;
      if (lost()) { Array.prototype.forEach.call($('sheet').querySelectorAll('button[data-act]'), function (b) { b.disabled = true; }); }
    } else { var d = $('detail'); if (d) { d.innerHTML = detail(ns); if (lost()) { Array.prototype.forEach.call(d.querySelectorAll('button[data-act]'), function (b) { b.disabled = true; }); } } }
  }

  function setState(s) { stateName = s; D = window.SFU.build(s); selNeed = null; render(); }
  var sel = $('proto-state');
  sel.innerHTML = window.SFU.states.map(function (s) { return '<option value="' + s[0] + '">' + s[1] + '</option>'; }).join('');
  sel.addEventListener('change', function () { setState(sel.value); try { sessionStorage.setItem('sfu-state', sel.value); } catch (e) { /* storage is optional */ } });
  var first = 'normal';
  try { first = sessionStorage.getItem('sfu-state') || 'normal'; } catch (e) { /* storage is optional */ }
  if (!window.SFU.states.some(function (s) { return s[0] === first; })) { first = 'normal'; }
  sel.value = first;
  window.addEventListener('hashchange', function () { render(); window.scrollTo(0, 0); });
  window.SFUsetState = function (s) { sel.value = s; setState(s); };
  setState(first);
})();
