/* Invented data for the prototype of the swarm view as a factory control room.
   Nothing in this file comes from a real system: the lines, agents, tasks,
   messages, accounts, dates and numbers are made up. Times are minutes before
   "now" unless a clock time is given.

   Census rule: one online session is one agent, and an agent is in exactly
   one line. An active member of an active campaign is in that campaign (in
   two campaigns: the newest membership; the other is named as "also in").
   Else the agent is in the line of its project. Else it is in "no project".
   Line IDs are stable: campaign:NAME, project:NAME, no-project. */
(function () {
  'use strict';

  var NOW = '14:30';
  var CAMPAIGNS = { 'search-rework': 1, 'billing-export': 1, 'docs-refresh': 1 };

  function rng(seed) {
    var s = seed >>> 0;
    return function () {
      s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
      return s / 4294967296;
    };
  }
  function lid(name) { return !name ? 'no-project' : name.indexOf(':') > 0 || name === 'no-project' ? name : (CAMPAIGNS[name] ? 'campaign:' : 'project:') + name; }

  /* id, home (campaign or project name), role, harness, model, account, pane,
     state, minutes in that state, hours online, work text, source of the work
     text, context percent used, more */
  function S(id, home, role, harness, model, account, pane, state, since, started, text, src, ctx, more) {
    var win = harness === 'claude' && model === 'opus' ? 1000 : harness === 'agy' ? 512 : harness === 'codex' ? 258 : 200;
    var o = {
      id: id, role: role, harness: harness, model: model, account: account, pane: pane,
      campaigns: CAMPAIGNS[home] ? [{ name: home, joined: started }] : [],
      project: CAMPAIGNS[home] ? null : (home || null),
      state: state, since: since, started: started,
      work: { text: text, src: src },
      ctx: ctx === null ? { known: false, reason: 'This harness keeps no record that the reader can read' }
        : { known: true, pct: ctx, used: Math.round(win * ctx / 100), window: win, compactions: 0, measured: 1 + (since % 4) },
      holds: [], queue: { pending: 0, oldest: 0 }, asked: [], regWaits: [], fanin: [], helpers: [], tracker: null
    };
    if (more) { for (var k in more) { if (k === 'compactions') { o.ctx.compactions = more[k]; } else { o[k] = more[k]; } } }
    return o;
  }

  /* The census: gives every agent exactly one line. */
  function census(stations) {
    stations.forEach(function (s) {
      var ms = s.campaigns.slice().sort(function (a, b) { return a.joined - b.joined; });
      if (ms.length) { s.line = 'campaign:' + ms[0].name; s.alsoIn = ms.slice(1).map(function (m) { return 'campaign:' + m.name; }); }
      else { s.line = s.project ? 'project:' + s.project : 'no-project'; s.alsoIn = []; }
    });
    return stations;
  }

  var LINES = [
    { name: 'search-rework', kind: 'campaign', purpose: 'Move search to the new ranking service with no downtime.', root: 'agent-4101', started: 9,
      flow: { planned: 2, dispatched: 1, in_progress: 5, review: 2, completed: 6 },
      gates: [
        { kind: 'Decision', text: 'Drop the old ranking table after the cutover?', owner: 'you', age: 42, need: 'n2' },
        { kind: 'Hold', text: 'No schema change until the index review is done', owner: 'agent-4101', age: 95 },
        { kind: 'Checkpoint', text: 'Shadow traffic report', owner: 'agent-4103', due: 'due in 40 min' }
      ] },
    { name: 'billing-export', kind: 'campaign', purpose: 'Nightly export of invoices in two formats.', root: 'agent-4111', started: 5,
      flow: { planned: 1, dispatched: 0, in_progress: 3, review: 1, completed: 2 },
      gates: [
        { kind: 'Question', text: 'Which export format first: CSV or Parquet?', owner: 'you', age: 18, need: 'n1' },
        { kind: 'Decision', text: 'Keep the nightly export on the old machine until the new one has run for a week?', owner: 'you', age: 1560, need: 'n13' }
      ] },
    { name: 'docs-refresh', kind: 'campaign', purpose: 'Bring the handbook in line with release 9.', root: 'agent-4121', started: 27,
      flow: { planned: 0, dispatched: 0, in_progress: 1, review: 0, completed: 7 }, gates: [] },
    { name: 'orchard', kind: 'project' }, { name: 'lantern', kind: 'project' }, { name: 'tidewater', kind: 'project' },
    { name: 'kestrel', kind: 'project' }, { name: 'pumice', kind: 'project' }, { name: 'quarry', kind: 'project' },
    { name: 'meadow', kind: 'project' }, { name: 'sable', kind: 'project' }, { name: 'thistle', kind: 'project' }, { name: 'umber', kind: 'project' },
    { name: 'granite', kind: 'project' }, { name: 'harbor', kind: 'project' }, { name: 'juniper', kind: 'project' },
    { name: 'no project', id: 'no-project', kind: 'none' }
  ];
  LINES.forEach(function (l) { l.id = l.id || lid(l.name); });

  var CORE = [
    S('agent-4101', 'search-rework', 'Root: plans the cutover', 'claude', 'opus', 'claude-a', 'w12:p1', 'working', 4, 9,
      'Sequencing the cutover: index build, shadow traffic, switch', 'task', 81,
      { compactions: 3, queue: { pending: 2, oldest: 6 }, tracker: 'DEMO-412',
        regWaits: [{ on: 'agent-4107', what: 'the latency figures', since: 60, need: 'n7' }],
        fanin: [
          { what: 'Shadow traffic report', total: 3, replied: 2, missing: ['agent-4103'], since: 88, state: 'open' },
          { what: 'Review of the cutover steps', total: 4, replied: 3, cancelled: 1, missing: [], since: 140, state: 'closed',
            note: '1 of 4 requests was cancelled. The other 3 replied, so the group is closed.' },
          { what: 'Check of the index sizes', total: 2, replied: 1, missing: [], since: 35, state: 'partly covered',
            note: '1 recipient is outside what this page can read, so its reply cannot be counted.' }
        ],
        helpers: [{ name: 'helper 1', task: 'Reads the plan of the index build', state: 'working' }, { name: 'helper 2', task: 'Lists the open review findings', state: 'finished' }] }),
    S('agent-4102', 'search-rework', 'Lead: index build', 'codex', 'gpt', 'codex-a', 'w12:p2', 'working', 22, 8,
      'Build the new index for the catalogue shard', 'assignment', 44,
      { holds: [{ what: 'Request from agent-4101: build the index for the catalogue shard', age: 22 }],
        asked: [{ to: 'agent-4107', what: 'the latency figures', since: 80, need: 'n7' }], tracker: 'DEMO-415' }),
    S('agent-4103', 'search-rework', 'Shadow traffic', 'claude', 'sonnet', 'claude-a', 'w12:p3', 'working', 9, 8,
      'Replaying the queries of yesterday against both rankers', 'prompt', 37, { tracker: 'DEMO-417' }),
    S('agent-4104', 'search-rework', 'Query parser', 'agy', 'gemini', 'agy-a', 'w12:p4', 'needs', 6, 7,
      'Rewriting the query parser for quoted phrases', 'task', 58, { tracker: 'DEMO-418' }),
    S('agent-4105', 'search-rework', 'Ranking tests', 'codex', 'gpt', 'codex-a', 'w12:p5', 'idle', 6, 7,
      'Ranking tests, once the parser interface is fixed', 'request', 29,
      { asked: [{ to: 'agent-4104', what: 'the parser interface', since: 6, need: 'n4' }], queue: { pending: 1, oldest: 6 } }),
    S('agent-4106', 'search-rework', 'Cutover runbook', 'claude', 'sonnet', 'claude-b', 'w12:p6', 'working', 31, 6,
      'Write the cutover runbook and the steps to go back', 'assignment', 52, { tracker: 'DEMO-421' }),
    S('agent-4107', 'search-rework', 'Latency probe', 'claude', 'opus', 'claude-a', 'w12:p7', 'stalled', 80, 8,
      'Measure the p95 latency of the new ranker under load', 'request', 92,
      { compactions: 2, holds: [{ what: 'Request from agent-4102: latency figures for the new ranker', age: 80 }], tracker: 'DEMO-419' }),
    S('agent-4108', 'search-rework', 'Reviewer: index build', 'codex', 'gpt', 'codex-b', 'w12:p8', 'finished', 12, 3,
      'Review of the batch writer: two findings', 'message', 33),
    S('agent-4109', 'search-rework', 'Old table removal', 'agy', 'gemini', 'agy-a', 'w12:p9', 'idle', 48, 6,
      'Removal of the old ranking table, once you decide', 'task', 18,
      { regWaits: [{ on: 'you', what: 'the decision on the old ranking table', since: 42, need: 'n2' }] }),

    S('agent-4111', 'billing-export', 'Root: nightly export', 'claude', 'opus', 'claude-b', 'w14:p1', 'working', 2, 5,
      'Coordinating the export: three assignments are open', 'task', 46, { tracker: 'DEMO-430' }),
    S('agent-4112', 'billing-export', 'CSV writer', 'codex', 'gpt', 'codex-a', 'w14:p2', 'working', 17, 5,
      'Write the CSV writer with running totals', 'assignment', 61, { tracker: 'DEMO-431' }),
    S('agent-4113', 'billing-export', 'Resume after failure', 'claude', 'sonnet', 'claude-a', 'w14:p3', 'working', 40, 5,
      'Making the export continue after a failed night', 'prompt', 76, { compactions: 1, tracker: 'DEMO-433' }),
    S('agent-4114', 'billing-export', 'Format choice', 'agy', 'gemini', 'agy-a', 'w14:p4', 'idle', 18, 4,
      'Asked you which export format comes first', 'message', 22,
      { asked: [{ to: 'you', what: 'your answer on the export format', since: 18, need: 'n1' }] }),
    S('agent-4115', 'billing-export', 'Parquet writer', 'codex', 'gpt', 'codex-b', 'w14:p5', 'idle', 15, 4,
      'Parquet writer, once the format order is known', 'request', 14,
      { regWaits: [{ on: 'you', what: 'the format order', since: 15, need: 'n1' }], queue: { pending: 1, oldest: 15 } }),
    /* The overlap example: a member of two campaigns. It is counted in the
       newer membership, billing-export, and named "also in" docs-refresh. */
    S('agent-4116', 'billing-export', 'Reviewer', 'claude', 'sonnet', 'claude-b', 'w14:p6', 'idle', 14, 4,
      'Review of the first writer, once there is one', 'request', 11,
      { regWaits: [{ on: 'you', what: 'the format order', since: 14, need: 'n1' }],
        campaigns: [{ name: 'billing-export', joined: 4 }, { name: 'docs-refresh', joined: 20 }] }),

    S('agent-4121', 'docs-refresh', 'Root: handbook', 'claude', 'sonnet', 'claude-b', 'w15:p1', 'idle', 50, 27,
      'Seven of eight chapters are done', 'task', 64, { compactions: 1, tracker: 'DEMO-388' }),
    S('agent-4122', 'docs-refresh', 'Chapter: backups', 'agy', 'gemini', 'agy-a', 'w15:p2', 'working', 12, 20,
      'Rewriting the chapter on backups', 'task', 41),
    S('agent-4123', 'docs-refresh', 'Chapter: upgrades', 'codex', 'gpt', 'codex-a', 'w15:p3', 'finished', 35, 20,
      'Chapter on upgrades: ready to read', 'message', 48),
    /* A local model: its subscription is not known. */
    S('agent-4124', 'docs-refresh', 'Glossary', 'hermes', 'local', null, 'w15:p4', 'idle', 120, 20,
      '', 'none', null)
  ];

  var TASKS = [
    'Port the date parser to the new tokenizer', 'Fix the flaky retry test in the upload queue',
    'Write the migration for invoice totals', 'Profile the cold start of the report job',
    'Add paging to the audit endpoint', 'Replace the hand-made cache with the shared one',
    'Trace the memory growth in the importer', 'Draft the changelog for release 9',
    'Review the change to the rate limiter', 'Split the settings module in two',
    'Benchmark the new index layout', 'Remove the dead feature flags',
    'Make the thumbnail job safe to run twice', 'Add a dry run to the cleanup script',
    'Tighten the timeouts of the sync client', 'Write tests for the address normalizer'
  ];
  var HM = [['claude', 'sonnet', 'claude-a'], ['codex', 'gpt', 'codex-a'], ['agy', 'gemini', 'agy-a'], ['claude', 'opus', 'claude-b'], ['codex', 'gpt', 'codex-b'], ['agy', 'gemini', 'agy-a']];

  /* A project line: n agents, with the given numbers of each state. */
  function projectLine(name, ws, firstId, n, counts, seed) {
    var r = rng(seed), out = [], states = [];
    ['needs', 'stalled', 'working', 'finished'].forEach(function (k) { for (var i = 0; i < (counts[k] || 0); i++) { states.push(k); } });
    while (states.length < n) { states.push('idle'); }
    for (var i = 0; i < n; i++) {
      var hm = HM[Math.floor(r() * HM.length)], state = states[i];
      var hasText = state !== 'idle' || r() < 0.3;
      var src = !hasText ? 'none' : (r() < 0.5 ? 'prompt' : (r() < 0.7 ? 'task' : 'message'));
      var since = state === 'working' ? 2 + Math.floor(r() * 50) : state === 'idle' ? 30 + Math.floor(r() * 2800) : 3 + Math.floor(r() * 60);
      var ctx = r() < 0.06 ? null : Math.floor(8 + r() * (state === 'idle' ? 70 : 78));
      var s = S('agent-' + (firstId + i), name, '', hm[0], hm[1], hm[2], ws + ':p' + (i + 1), state, since,
        1 + Math.floor(r() * 90), hasText ? TASKS[Math.floor(r() * TASKS.length)] : '', src, ctx);
      if (state === 'stalled') { s.queue = { pending: 2, oldest: since }; }
      /* An agent that has been idle for more than a day has an old measurement. */
      if (s.ctx.known && state === 'idle' && since > 1440) { s.ctx.measured = since; }
      out.push(s);
    }
    return out;
  }

  function baseStations(hundred) {
    var a = CORE.map(function (s) { return JSON.parse(JSON.stringify(s)); });
    a = a.concat(projectLine('orchard', 'w20', 4131, 21, { working: 3, finished: 1 }, 11));
    a = a.concat(projectLine('lantern', 'w21', 4152, 9, { needs: 1, working: 2 }, 23));
    a = a.concat(projectLine('tidewater', 'w22', 4161, 7, { stalled: 1, working: 1, finished: 1 }, 37));
    a = a.concat(projectLine('kestrel', 'w23', 4171, 5, { needs: 1 }, 41));
    a = a.concat(projectLine('quarry', 'w25', 4191, 1, { finished: 1 }, 67));
    if (hundred) {
      /* 100 agents in 13 lines: 3 campaigns (19), 9 projects (80), no project (1). */
      a = a.concat(projectLine('meadow', 'w30', 4301, 4, {}, 113));
      a = a.concat(projectLine('granite', 'w26', 4201, 14, { working: 6, needs: 1, finished: 1 }, 71));
      a = a.concat(projectLine('harbor', 'w27', 4221, 11, { working: 5, stalled: 1 }, 83));
      a = a.concat(projectLine('juniper', 'w28', 4241, 8, { working: 3, finished: 1 }, 97));
      a.push(S('agent-4290', '', '', 'codex', 'gpt', null, 'w40:p1', 'working', 7, 1, 'Sorting old notes', 'task', 21));
    } else {
      a = a.concat(projectLine('pumice', 'w24', 4181, 2, {}, 53));
      /* The long tail: projects whose agents are all idle. */
      a = a.concat(projectLine('meadow', 'w30', 4301, 8, {}, 113));
      a = a.concat(projectLine('sable', 'w31', 4311, 1, {}, 127));
      a = a.concat(projectLine('thistle', 'w32', 4313, 1, {}, 131));
      a = a.concat(projectLine('umber', 'w33', 4315, 1, {}, 137));
    }
    /* Only the named examples are at 90% or more. */
    a.forEach(function (s) { if (s.project && s.ctx.known && s.ctx.pct >= 90) { s.ctx.pct = 72; } });
    var byId = {}; a.forEach(function (s) { byId[s.id] = s; });
    /* A few fixed facts that the rows of "Needs you" refer to. */
    byId['agent-4131'].state = 'idle'; byId['agent-4131'].since = 70;
    byId['agent-4131'].work = { text: 'Migration plan for the order tables: asked you to read it', src: 'message' };
    byId['agent-4131'].asked = [{ to: 'you', what: 'your reading of the migration plan', since: 70, need: 'n3' }];
    /* Idle for four days: its last measurement is historic, so it is not a risk now. */
    byId['agent-4136'].ctx = { known: true, pct: 94, used: 243, window: 258, compactions: 4, measured: 5760 };
    byId['agent-4136'].state = 'idle'; byId['agent-4136'].since = 5760;
    byId['agent-4152'].since = 25; byId['agent-4171'].since = 3; byId['agent-4161'].since = 50;
    byId['agent-4165'].queue = { pending: 3, oldest: 125 };
    /* Two sessions that are helper conversations, counted as agents for now. */
    byId['agent-4140'].countedHelper = true; byId['agent-4141'].countedHelper = true;
    return census(a);
  }

  /* subject: the agent the row is about, or "you". cause: rows with the same
     cause are one group. Waiters are not stored here: the page derives them
     from the agents' own records (asked, with no reply yet; registered wait). */
  function baseNeeds() {
    return [
      { id: 'n1', group: 'answer', kind: 'Question', title: 'Which export format first: CSV or Parquet?', line: 'billing-export', station: 'agent-4114', age: 18,
        detail: 'agent-4114 asked on the board. With no answer the board takes its default, CSV, at 15:10.',
        acts: ['board', 'reply'] },
      { id: 'n2', group: 'answer', kind: 'Decision', title: 'Drop the old ranking table after the cutover?', line: 'search-rework', station: 'agent-4101', age: 42,
        detail: 'An open decision of the line, asked by its root. agent-4109 does the removal when you say yes.',
        acts: ['write'] },
      { id: 'n13', group: 'answer', kind: 'Decision', title: 'Keep the nightly export on the old machine until the new one has run for a week?', line: 'billing-export', station: 'agent-4111', age: 1560,
        detail: 'An open decision of the line. It is older than 24 hours and no agent has a registered wait on it. It stays in this list until it is settled, expired or given to another person.',
        acts: ['write'] },
      { id: 'n3', group: 'answer', kind: 'Sent to you', title: 'Request from agent-4131: read the migration plan for the order tables', line: 'orchard', station: 'agent-4131', age: 70,
        detail: 'agent-4131 sent you a request. It has no reply yet.', delivery: 'd-11',
        acts: ['ack', 'reply'] },
      { id: 'n4', group: 'unblock', kind: 'Your turn', title: 'agent-4104 waits for you in its pane', line: 'search-rework', station: 'agent-4104', age: 6,
        detail: 'Its pane (Herdr #12 · tab 4) shows a question that only you can answer there. This page cannot see what it asks. Go to that pane to answer.',
        acts: [] },
      { id: 'n5', group: 'unblock', kind: 'Your turn', title: 'agent-4152 waits for you in its pane', line: 'lantern', station: 'agent-4152', age: 25,
        detail: 'Its pane (Herdr #21 · tab 1) shows a question that only you can answer there. Go to that pane to answer.', acts: [] },
      { id: 'n6', group: 'unblock', kind: 'Your turn', title: 'agent-4171 waits for you in its pane', line: 'kestrel', station: 'agent-4171', age: 3,
        detail: 'Its pane (Herdr #23 · tab 1) shows a question that only you can answer there. Go to that pane to answer.', acts: [] },
      { id: 'n7', group: 'look', kind: 'Stalled', title: 'agent-4107 has held a request for 1 h 20, and no tool call is open', line: 'search-rework', station: 'agent-4107', age: 80,
        detail: 'It holds the request for the latency figures. Its context is 92% used after 2 compactions.',
        acts: ['write'] },
      { id: 'n8', group: 'look', kind: 'Failed', cause: 'turn-ended', title: '3 deliveries to agent-4165 failed', line: 'tidewater', station: 'agent-4165', age: 125,
        detail: 'All three failed for the same reason: the turn of the agent ended before it took them. The oldest is from agent-4162.',
        delivery: 'd-12', acts: ['cancel', 'write'] },
      { id: 'n10', group: 'look', kind: 'Stalled', cause: 'queue-not-taken', title: 'agent-4161 has 2 deliveries in its queue and has not taken them for 50 min', line: 'tidewater', station: 'agent-4161', age: 50,
        detail: 'The agent is online and idle. Its pane does not show that it works.', acts: ['write'] },
      { id: 'n9', group: 'look', kind: 'Handoff due', title: 'The root of search-rework has compacted 3 times and is due for a handoff', line: 'search-rework', station: 'agent-4101', age: 35,
        detail: 'The line allows 3 compactions for its root. agent-4101 reached that 35 min ago.', acts: ['write'] }
    ];
  }

  /* Standing rows: older than 24 hours with no waiter, or a stopped agent with
     no waiter. They are folded the same way on every screen. */
  function baseStanding() {
    return [
      { cause: 'Stopped agents that left deliveries in their queue', count: 41, oldest: '73 d', rows: [
        ['agent-3907', 'orchard', 'stopped 3 h ago · 2 deliveries left · no agent waits'],
        ['agent-3711', 'tidewater', 'stopped 6 d ago · 1 delivery left · no agent waits'],
        ['agent-3502', 'kestrel', 'stopped 73 d ago · 4 deliveries left · no agent waits']] },
      { cause: 'Notices sent to you, not acknowledged, older than 24 hours', count: 12, oldest: '19 d', rows: [
        ['agent-4020', 'lantern', 'notice · 2 d old · no agent waits'],
        ['agent-3888', 'orchard', 'notice · 19 d old · no agent waits']] },
      { cause: 'Failed deliveries older than 24 hours', count: 2, oldest: '4 d', rows: [
        ['agent-3990', 'quarry', 'failed 4 d ago · no agent waits'],
        ['agent-3992', 'quarry', 'failed 3 d ago · no agent waits']] }
    ];
  }

  /* Quota readings. The number of agents per subscription is not stored
     here: the page counts it from the agents' own account values. */
  function baseQuota() {
    return [
      { account: 'claude-a', harness: 'claude', age: 2, windows: [
        { name: 'Week', left: 62, elapsed: 55, resets: 'in 3 d 4 h', applies: 'all models' },
        { name: '5 hours', left: 35, elapsed: 56, resets: 'in 2 h 10 min', applies: 'all models' }] },
      { account: 'claude-b', harness: 'claude', age: 2, windows: [
        { name: 'Week', left: 91, elapsed: 12, resets: 'in 6 d 3 h', applies: 'all models' }] },
      { account: 'codex-a', harness: 'codex', age: 3, windows: [
        { name: 'Week', left: 48, elapsed: 83, resets: 'in 1 d 5 h', applies: 'all models' }] },
      { account: 'codex-b', harness: 'codex', age: 3, windows: [
        { name: 'Week', left: 12, elapsed: 26, resets: 'in 5 d 4 h', applies: 'all models' }] },
      { account: 'agy-a', harness: 'agy', age: 4, windows: [
        { name: null, left: 9, elapsed: null, resets: 'in 1 d 16 h', applies: 'not stated by the service' },
        { name: null, left: 99, elapsed: null, resets: 'in 1 d 16 h', applies: 'not stated by the service' }] },
      { account: 'codex-c', harness: 'codex', age: 11520, windows: [
        { name: 'Month', left: 100, elapsed: 28, resets: 'in 21 d', applies: 'all models' }] }
    ];
  }

  /* The journal of the day. Every entry names its source of time. There is
     no "landed" type: the page has no evidence of a landing on trunk. */
  var SRCS = { completed: 'ledger journal', decided: 'ledger journal', reply: 'event time', started: 'session start', stopped: 'session end',
    handoff: 'event time', compaction: 'event time', you: 'event time' };
  function baseLog() {
    return [
      ['14:21', 'reply', 'billing-export', 'agent-4112', 'Reply to the request of agent-4111: the CSV writer handles totals', null],
      ['14:12', 'completed', 'search-rework', 'agent-4108', 'Review of the batch writer', 'DEMO-415'],
      ['14:05', 'completed', 'orchard', 'agent-4133', 'Paging for the audit endpoint', 'DEMO-402'],
      ['13:55', 'completed', 'docs-refresh', 'agent-4123', 'Chapter on upgrades', 'DEMO-388'],
      ['13:55', 'handoff', 'search-rework', 'agent-4101', 'The root reached its limit of 3 compactions', null],
      ['13:48', 'you', 'billing-export', 'agent-4111', 'You wrote to agent-4111', null],
      ['13:40', 'decided', 'docs-refresh', 'agent-4121', 'Decision settled: the glossary stays in one file', 'DEMO-388'],
      ['13:20', 'started', 'search-rework', 'agent-4108', 'agent-4108 came online', null],
      ['13:02', 'reply', 'search-rework', 'agent-4103', 'Reply to the request of agent-4101: shadow traffic is set up', null],
      ['12:30', 'completed', 'billing-export', 'agent-4113', 'Export keeps a checkpoint', 'DEMO-433'],
      ['12:02', 'compaction', 'search-rework', 'agent-4107', 'agent-4107 compacted for the second time', null],
      ['11:47', 'decided', 'search-rework', 'agent-4101', 'Decision settled: shadow traffic runs for one day', 'DEMO-412'],
      ['11:15', 'stopped', 'tidewater', 'agent-4168', 'agent-4168 stopped', null],
      ['10:58', 'completed', 'search-rework', 'agent-4102', 'Batch writer for the index', 'DEMO-415'],
      ['10:40', 'reply', 'orchard', 'agent-4134', 'Reply to the request of agent-4131: the totals migration is safe to rerun', null],
      ['10:12', 'completed', 'search-rework', 'agent-4104', 'Grammar for quoted phrases', 'DEMO-418'],
      ['09:31', 'started', 'billing-export', 'agent-4111', 'agent-4111 came online', null],
      ['09:05', 'completed', 'kestrel', 'agent-4172', 'Timeouts of the sync client', 'DEMO-361'],
      ['08:40', 'completed', 'docs-refresh', 'agent-4121', 'Chapter on monitoring', 'DEMO-388'],
      ['07:58', 'completed', 'orchard', 'agent-4138', 'Tests for the address normalizer', 'DEMO-390'],
      ['06:14', 'reply', 'lantern', 'agent-4154', 'Reply to the request of agent-4152: the flags are removed', null],
      ['05:30', 'started', 'search-rework', 'agent-4101', 'agent-4101 came online', null],
      ['03:12', 'completed', 'tidewater', 'agent-4162', 'Thumbnail job can run twice', 'DEMO-352'],
      ['01:45', 'stopped', 'orchard', 'agent-4139', 'agent-4139 stopped', null],
      ['00:20', 'completed', 'orchard', 'agent-4139', 'Changelog draft for release 9', 'DEMO-399']
    ].map(function (e) { return { t: e[0], kind: e[1], line: lid(e[2]), station: e[3], text: e[4], ref: e[5], src: SRCS[e[1]] }; });
  }
  var KINDS = ['completed', 'decided', 'reply', 'started', 'stopped', 'handoff', 'compaction', 'you'];
  /* Totals of a period come from their own count, never from the list on the
     page. For 8 and 24 hours the invented journal is counted in full here.
     For 7 days the numbers are given, as a count query would give them. */
  function totals(log, shiftStart) {
    function tally(list) { var t = {}; KINDS.forEach(function (k) { t[k] = 0; }); list.forEach(function (e) { t[e.kind]++; }); t.all = list.length; return t; }
    return {
      '4 hours': tally(log.filter(function (e) { return e.t >= '10:30'; })),
      '8 hours': tally(log.filter(function (e) { return e.t >= shiftStart; })),
      '24 hours': tally(log),
      '7 days': log.length ? { completed: 61, decided: 9, reply: 118, started: 44, stopped: 39, handoff: 6, compaction: 21, you: 17, all: 315 } : tally([])
    };
  }

  /* Deliveries. Each has one recipient. "req" names the request of a reply. */
  function baseMessages() {
    return [
      { id: 'd-21', t: '14:24', from: 'agent-4105', to: 'agent-4104', kind: 'request', line: 'search-rework', text: 'Parser interface for the ranking tests', state: 'in the queue, not taken yet' },
      { id: 'd-20', t: '14:21', from: 'agent-4112', to: 'agent-4111', kind: 'reply', req: 'd-07', line: 'billing-export', text: 'The CSV writer handles totals', state: 'read' },
      { id: 'd-19', t: '14:18', from: 'agent-4108', to: 'agent-4102', kind: 'reply', req: 'd-09', line: 'search-rework', text: 'Review of the batch writer: two findings', state: 'read' },
      { id: 'd-18', t: '14:16', from: 'agent-4115', to: 'agent-4114', kind: 'notice', line: 'billing-export', text: 'I wait for the format order', state: 'in the queue, not taken yet' },
      { id: 'd-17', t: '14:12', from: 'agent-4114', to: 'you', kind: 'request', line: 'billing-export', text: 'Which export format first: CSV or Parquet?', state: 'asked you, no reply yet' },
      { id: 'd-16', t: '13:48', from: 'agent-4101', to: 'you', kind: 'request', line: 'search-rework', text: 'Drop the old ranking table after the cutover?', state: 'asked you, no reply yet' },
      { id: 'd-15', t: '13:40', from: 'agent-4122', to: 'agent-4121', kind: 'notice', line: 'docs-refresh', text: 'Backups chapter: half done', state: 'read' },
      { id: 'd-14', t: '13:10', from: 'agent-4102', to: 'agent-4107', kind: 'request', line: 'search-rework', text: 'Latency figures for the new ranker', state: 'held for 1 h 20, no reply yet' },
      { id: 'd-13', t: '13:02', from: 'agent-4103', to: 'agent-4101', kind: 'reply', req: 'd-05', line: 'search-rework', text: 'Shadow traffic is set up', state: 'read' },
      { id: 'd-10', t: '12:51', from: 'agent-4101', to: 'agent-4106', kind: 'notice', line: 'search-rework', text: 'The runbook needs a section on going back', state: 'read' },
      { id: 'd-12', t: '12:25', from: 'agent-4162', to: 'agent-4165', kind: 'request', line: 'tidewater', text: 'Check the thumbnail sizes after the change', state: 'failed' },
      { id: 'd-11', t: '13:20', from: 'agent-4131', to: 'you', kind: 'request', line: 'orchard', text: 'Read the migration plan for the order tables', state: 'asked you, no reply yet' }
    ].map(function (m) { m.line = lid(m.line); return m; });
  }

  function build(state) {
    var hundred = state === 'hundred';
    var d = {
      state: state || 'normal', now: NOW, today: '5 March', shiftStart: '06:30', periodStart: { '4 hours': '10:30', '8 hours': '06:30' },
      /* Five sources, each with its own age and status. Ages are in seconds. */
      observed: {
        store: { age: 2, status: 'ok' }, panes: { age: 5, status: 'ok' },
        windows: { age: 60, status: 'ok' }, quota: { age: 140, status: 'ok' }, tokens: { age: 260, status: 'ok' }
      },
      /* Actions with an effect need a fresh snapshot of the same stream epoch. */
      live: { connected: true, streamEpoch: 7, snapshotEpoch: 7 },
      stations: baseStations(hundred), needs: baseNeeds(), standing: baseStanding(),
      tokens: { total: 459, unit: 'million tokens, input and output together', scope: 'all agents on this machine, all subscriptions',
        period: 'the UTC day so far: 00:00 UTC to 22:26 UTC', bucket: 'It is a count per UTC day, not an exact rolling 24 hours.',
        fidelity: 'Counted from the records of claude and codex. Estimated for agy. Local models are not counted.' },
      quota: baseQuota(), log: baseLog(), logCap: 12, decidedFrom: '1 March', messages: baseMessages(),
      offline: { 'campaign:search-rework': 2, 'campaign:docs-refresh': 5 }, lastStop: null
    };
    d.needs.forEach(function (n) { n.line = lid(n.line); });

    if (hundred) {
      d.needs.push(
        { id: 'n11', group: 'unblock', kind: 'Your turn', title: 'agent-4201 waits for you in its pane', line: lid('granite'), station: 'agent-4201', age: 11,
          detail: 'Its pane (Herdr #26 · tab 1) shows a question that only you can answer there. Go to that pane to answer.', acts: [] },
        { id: 'n12', group: 'look', kind: 'Stalled', cause: 'queue-not-taken', title: 'agent-4221 has 2 deliveries in its queue and has not taken them for 38 min', line: lid('harbor'), station: 'agent-4221', age: 38,
          detail: 'The agent is online and idle. Its pane does not show that it works.', acts: ['write'] });
      /* A flood with one cause: twelve agents with failed deliveries. */
      for (var i = 0; i < 11; i++) {
        d.needs.push({ id: 'n' + (20 + i), group: 'look', kind: 'Failed', cause: 'turn-ended', title: '1 delivery to agent-' + (4202 + i) + ' failed', line: lid('granite'),
          station: 'agent-' + (4202 + i), age: 4 + i, detail: 'The turn of the agent ended before it took the delivery.', acts: ['cancel'], delivery: 'd-12' });
      }
      /* A long list of gates: the two that wait for you must stay easy to find. */
      var g = d.lines0 = JSON.parse(JSON.stringify(LINES));
      for (var j = 0; j < 12; j++) {
        g[0].gates.push({ kind: j % 3 ? 'Checkpoint' : 'Hold', text: (j % 3 ? 'Checkpoint: shard ' : 'Hold: no write to shard ') + (j + 1) + (j % 3 ? ' is indexed' : ' during the copy'),
          owner: 'agent-410' + (1 + j % 6), age: 12 + 7 * j });
      }
      g[0].gates.push({ kind: 'Question', text: 'May the cutover run during the day?', owner: 'you', age: 9, need: 'n14' });
      d.needs.push({ id: 'n14', group: 'answer', kind: 'Question', title: 'May the cutover run during the day?', line: lid('search-rework'), station: 'agent-4101', age: 9,
        detail: 'The root of the line asked. The cutover waits for the answer.', acts: ['write'] });
    }

    if (state === 'empty') {
      d.stations = census(projectLine('orchard', 'w20', 4131, 7, {}, 11).concat(projectLine('lantern', 'w21', 4152, 4, {}, 23)).concat(projectLine('pumice', 'w24', 4181, 1, {}, 53)));
      d.stations.forEach(function (s) { if (s.ctx.known && s.ctx.pct > 80) { s.ctx.pct = 61; } });
      d.needs = []; d.standing = []; d.log = []; d.messages = []; d.offline = {};
      d.quota.forEach(function (q) { q.windows.forEach(function (w) { if (w.left < 15) { w.left = 54; } }); });
    }

    if (state === 'none') {
      d.stations = []; d.messages = []; d.lastStop = '03:40';
      d.offline = { 'campaign:search-rework': 11, 'campaign:docs-refresh': 9, 'campaign:billing-export': 6 };
      d.needs = d.needs.filter(function (n) { return n.id === 'n3' || n.id === 'n13'; });
      d.needs.forEach(function (n) { n.age += 600; });
      d.log = d.log.filter(function (e) { return e.t < '03:30'; }).concat([{ t: '03:40', kind: 'stopped', line: lid('orchard'), station: 'agent-4139', text: 'The last agent stopped: agent-4139', ref: null, src: 'session end' }]);
      d.log.sort(function (a, b) { return a.t < b.t ? 1 : -1; });
    }

    if (state === 'stale') {
      /* The stream came back with a new epoch, but no fresh snapshot of that
         epoch has arrived yet. The page shows the last known state. */
      d.observed.store = { age: 252, status: 'lost', at: '14:26' };
      d.observed.panes = { age: 255, status: 'lost', at: '14:26' };
      d.observed.windows = { age: 254, status: 'lost', at: '14:26' };
      d.observed.quota = { age: 380, status: 'lost', at: '14:24' };
      d.observed.tokens = { age: 500, status: 'lost', at: '14:22' };
      d.live = { connected: false, streamEpoch: 8, snapshotEpoch: 7 };
    }

    if (state === 'degraded') {
      /* Three sources failed; the store and the token count are healthy. Each
         failed source keeps its last good reading with its own age. The
         reason is a fixed status, never the raw message of a collector. */
      d.observed.panes = { age: 1680, status: 'failed', at: '14:02', reason: 'no answer' };
      d.observed.windows = { age: 1500, status: 'failed', at: '14:05', reason: 'no answer' };
      d.observed.quota = { age: 5400, status: 'failed', at: '13:00', reason: 'no answer' };
      d.stations.forEach(function (s, i) {
        /* Without the pane read the page has only what each agent reported itself:
           busy or idle. "Needs you" and "finished" cannot be told apart from idle. */
        if (s.state === 'needs' || s.state === 'finished') { s.state = 'idle'; }
        s.selfReported = true;
        if (s.ctx.known && s.ctx.measured < 1440) { s.ctx.measured = 25 + (i % 5); }
      });
      d.needs = d.needs.filter(function (n) { return n.kind !== 'Your turn'; });
      d.quota.forEach(function (q) { if (q.age < 1440) { q.age = 90; } });
    }

    /* Lines of this state: every line that has an agent online, and every
       campaign whose agents are all offline. */
    var seen = {}; d.stations.forEach(function (s) { seen[s.line] = 1; });
    d.lines = (d.lines0 || JSON.parse(JSON.stringify(LINES))).filter(function (l) { return seen[l.id] || d.offline[l.id]; });
    delete d.lines0;
    if (state === 'empty') { d.lines.forEach(function (l) { if (l.gates) { l.gates = []; } }); }
    d.totals = totals(d.log, d.shiftStart);
    return d;
  }

  window.SFU = { build: build, kinds: KINDS, lid: lid, states: [
    ['normal', 'Normal day'], ['empty', 'Nothing to report'], ['stale', 'Connection lost'],
    ['degraded', 'Three sources failed'], ['hundred', '100 agents'], ['none', 'No agents online']] };
})();
