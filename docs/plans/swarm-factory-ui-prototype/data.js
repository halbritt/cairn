/* Invented data for the prototype of the swarm view as a factory control room.
   Nothing in this file comes from a real system: the lines, agents, tasks,
   messages, accounts and numbers are made up. The shape follows section 3 of
   ../swarm-factory-ui.md. Times are minutes before "now" unless a clock time
   is given. */
(function () {
  'use strict';

  var NOW = '14:30';

  function rng(seed) {
    var s = seed >>> 0;
    return function () {
      s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
      return s / 4294967296;
    };
  }

  /* id, line, role, harness, model, account, pane, state, since, startedHours,
     work text, source of the work text, context percent, more */
  function S(id, line, role, harness, model, account, pane, state, since, started, text, src, ctx, more) {
    var win = harness === 'claude' && model === 'opus' ? 1000 : harness === 'agy' ? 512 : harness === 'codex' ? 258 : 200;
    var o = {
      id: id, line: line, role: role, harness: harness, model: model, account: account, pane: pane,
      state: state, since: since, started: started,
      work: { text: text, src: src },
      ctx: ctx === null ? { known: false, reason: 'This harness keeps no record that the reader can read' }
        : { known: true, pct: ctx, used: Math.round(win * ctx / 100), window: win, compactions: 0, measured: 1 + (since % 4) },
      holds: [], queue: { pending: 0, oldest: 0 }, waitsOn: [], tracker: null
    };
    if (more) { for (var k in more) { if (k === 'compactions') { o.ctx.compactions = more[k]; } else { o[k] = more[k]; } } }
    return o;
  }

  var LINES = [
    { id: 'search-rework', kind: 'campaign', purpose: 'Move search to the new ranking service with no downtime.', root: 'agent-4101', started: 9,
      flow: { planned: 2, dispatched: 1, in_progress: 5, review: 2, completed: 6 },
      gates: [
        { kind: 'Decision', text: 'Drop the old ranking table after the cutover?', owner: 'you', age: 42, open: true },
        { kind: 'Hold', text: 'No schema change until the index review is done', owner: 'agent-4101', age: 95, open: true },
        { kind: 'Checkpoint', text: 'Shadow traffic report', owner: 'agent-4103', due: 'due in 40 min', open: true }
      ] },
    { id: 'billing-export', kind: 'campaign', purpose: 'Nightly export of invoices in two formats.', root: 'agent-4111', started: 5,
      flow: { planned: 1, dispatched: 0, in_progress: 3, review: 1, completed: 2 },
      gates: [ { kind: 'Question', text: 'Which export format first: CSV or Parquet?', owner: 'you', age: 18, open: true } ] },
    { id: 'docs-refresh', kind: 'campaign', purpose: 'Bring the handbook in line with release 9.', root: 'agent-4121', started: 27,
      flow: { planned: 0, dispatched: 0, in_progress: 1, review: 0, completed: 7 }, gates: [] },
    { id: 'orchard', kind: 'project' }, { id: 'lantern', kind: 'project' }, { id: 'tidewater', kind: 'project' },
    { id: 'kestrel', kind: 'project' }, { id: 'pumice', kind: 'project' }, { id: 'quarry', kind: 'project' },
    { id: 'meadow', kind: 'project' }, { id: 'sable', kind: 'project' }, { id: 'thistle', kind: 'project' }, { id: 'umber', kind: 'project' }
  ];

  var CORE = [
    S('agent-4101', 'search-rework', 'Root: plans the cutover', 'claude', 'opus', 'claude-a', 'w12:p1', 'working', 4, 9,
      'Sequencing the cutover: index build, shadow traffic, switch', 'task', 81,
      { compactions: 3, queue: { pending: 2, oldest: 6 }, tracker: 'DEMO-412',
        waitsOn: [{ id: 'agent-4103', what: 'the shadow traffic report (2 of 3 replies are in)', since: 88 }] }),
    S('agent-4102', 'search-rework', 'Lead: index build', 'codex', 'gpt', 'codex-a', 'w12:p2', 'working', 22, 8,
      'Build the new index for the catalogue shard', 'assignment', 44,
      { holds: [{ what: 'Request from agent-4101: build the index for the catalogue shard', age: 22 }],
        waitsOn: [{ id: 'agent-4107', what: 'the latency figures', since: 64 }], tracker: 'DEMO-415' }),
    S('agent-4103', 'search-rework', 'Shadow traffic', 'claude', 'sonnet', 'claude-a', 'w12:p3', 'working', 9, 8,
      'Replaying yesterday’s queries against both rankers', 'prompt', 37, { tracker: 'DEMO-417' }),
    S('agent-4104', 'search-rework', 'Query parser', 'agy', 'gemini', 'agy-a', 'w12:p4', 'needs', 6, 7,
      'Rewriting the query parser for quoted phrases', 'task', 58, { tracker: 'DEMO-418' }),
    S('agent-4105', 'search-rework', 'Ranking tests', 'codex', 'gpt', 'codex-a', 'w12:p5', 'idle', 6, 7,
      'Ranking tests, once the parser interface is fixed', 'request', 29,
      { waitsOn: [{ id: 'agent-4104', what: 'the parser interface', since: 6 }], queue: { pending: 1, oldest: 6 } }),
    S('agent-4106', 'search-rework', 'Cutover runbook', 'claude', 'sonnet', 'claude-b', 'w12:p6', 'working', 31, 6,
      'Write the cutover runbook and the steps to go back', 'assignment', 52, { tracker: 'DEMO-421' }),
    S('agent-4107', 'search-rework', 'Latency probe', 'claude', 'opus', 'claude-a', 'w12:p7', 'stalled', 80, 8,
      'Measure the p95 latency of the new ranker under load', 'request', 92,
      { compactions: 2, holds: [{ what: 'Request from agent-4102: latency figures for the new ranker', age: 80 }], tracker: 'DEMO-419' }),
    S('agent-4108', 'search-rework', 'Reviewer: index build', 'codex', 'gpt', 'codex-b', 'w12:p8', 'finished', 12, 3,
      'Review of the batch writer: two findings', 'message', 33),
    S('agent-4109', 'search-rework', 'Old table removal', 'agy', 'gemini', 'agy-a', 'w12:p9', 'idle', 48, 6,
      'Removal of the old ranking table, once you decide', 'task', 18,
      { waitsOn: [{ id: 'you', what: 'the decision on the old ranking table', since: 42 }] }),

    S('agent-4111', 'billing-export', 'Root: nightly export', 'claude', 'opus', 'claude-b', 'w14:p1', 'working', 2, 5,
      'Coordinating the export: three assignments are open', 'task', 46, { tracker: 'DEMO-430' }),
    S('agent-4112', 'billing-export', 'CSV writer', 'codex', 'gpt', 'codex-a', 'w14:p2', 'working', 17, 5,
      'Write the CSV writer with running totals', 'assignment', 61, { tracker: 'DEMO-431' }),
    S('agent-4113', 'billing-export', 'Resume after failure', 'claude', 'sonnet', 'claude-a', 'w14:p3', 'working', 40, 5,
      'Making the export continue after a failed night', 'prompt', 76, { compactions: 1, tracker: 'DEMO-433' }),
    S('agent-4114', 'billing-export', 'Format choice', 'agy', 'gemini', 'agy-a', 'w14:p4', 'idle', 18, 4,
      'Asked you which export format comes first', 'message', 22,
      { waitsOn: [{ id: 'you', what: 'your answer on the export format', since: 18 }] }),
    S('agent-4115', 'billing-export', 'Parquet writer', 'codex', 'gpt', 'codex-b', 'w14:p5', 'idle', 15, 4,
      'Parquet writer, once the format order is known', 'request', 14,
      { waitsOn: [{ id: 'agent-4114', what: 'the format order', since: 15 }], queue: { pending: 1, oldest: 15 } }),
    S('agent-4116', 'billing-export', 'Reviewer', 'claude', 'sonnet', 'claude-b', 'w14:p6', 'idle', 14, 4,
      'Review of the first writer, once there is one', 'request', 11,
      { waitsOn: [{ id: 'agent-4114', what: 'the format order', since: 14 }] }),

    S('agent-4121', 'docs-refresh', 'Root: handbook', 'claude', 'sonnet', 'claude-b', 'w15:p1', 'idle', 50, 27,
      'Seven of eight chapters are done', 'task', 64, { compactions: 1, tracker: 'DEMO-388' }),
    S('agent-4122', 'docs-refresh', 'Chapter: backups', 'agy', 'gemini', 'agy-a', 'w15:p2', 'working', 12, 20,
      'Rewriting the chapter on backups', 'task', 41),
    S('agent-4123', 'docs-refresh', 'Chapter: upgrades', 'codex', 'gpt', 'codex-a', 'w15:p3', 'finished', 35, 20,
      'Chapter on upgrades: ready to read', 'message', 48),
    S('agent-4124', 'docs-refresh', 'Glossary', 'hermes', 'local', 'local', 'w15:p4', 'idle', 120, 20,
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
      out.push(s);
    }
    return out;
  }

  function baseStations() {
    var a = CORE.map(function (s) { return JSON.parse(JSON.stringify(s)); });
    a = a.concat(projectLine('orchard', 'w20', 4131, 21, { working: 3, finished: 1 }, 11));
    a = a.concat(projectLine('lantern', 'w21', 4152, 9, { needs: 1, working: 2 }, 23));
    a = a.concat(projectLine('tidewater', 'w22', 4161, 7, { stalled: 1, working: 1, finished: 1 }, 37));
    a = a.concat(projectLine('kestrel', 'w23', 4171, 5, { needs: 1 }, 41));
    a = a.concat(projectLine('pumice', 'w24', 4181, 2, {}, 53));
    a = a.concat(projectLine('quarry', 'w25', 4191, 1, { finished: 1 }, 67));
    /* The long tail: projects whose agents are all idle. */
    a = a.concat(projectLine('meadow', 'w30', 4301, 8, {}, 113));
    a = a.concat(projectLine('sable', 'w31', 4311, 1, {}, 127));
    a = a.concat(projectLine('thistle', 'w32', 4313, 1, {}, 131));
    a = a.concat(projectLine('umber', 'w33', 4315, 1, {}, 137));
    a.forEach(function (s) { if (/^(meadow|sable|thistle|umber|pumice)$/.test(s.line) && s.ctx.known && s.ctx.pct >= 90) { s.ctx.pct = 72; } });
    var byId = {}; a.forEach(function (s) { byId[s.id] = s; });
    /* A few fixed facts that the rows of "Needs you" refer to. */
    byId['agent-4131'].state = 'idle'; byId['agent-4131'].since = 70;
    byId['agent-4131'].work = { text: 'Migration plan for the order tables: asked you to read it', src: 'message' };
    byId['agent-4131'].waitsOn = [{ id: 'you', what: 'your reading of the migration plan', since: 70 }];
    /* Idle for four days: its last measurement is old, so it is not an alarm. */
    byId['agent-4136'].ctx = { known: true, pct: 94, used: 243, window: 258, compactions: 4, measured: 5760, old: true };
    byId['agent-4136'].state = 'idle'; byId['agent-4136'].since = 5760;
    byId['agent-4152'].since = 25; byId['agent-4171'].since = 3; byId['agent-4161'].since = 50;
    byId['agent-4165'].queue = { pending: 3, oldest: 125 };
    return a;
  }

  function baseNeeds() {
    return [
      { id: 'n1', group: 'answer', kind: 'Question', title: 'Which export format first: CSV or Parquet?', line: 'billing-export', station: 'agent-4114', age: 18,
        waiters: ['agent-4115', 'agent-4116'],
        detail: 'agent-4114 asked on the board. With no answer the board takes its default, CSV, at 15:10.',
        action: 'Answer on the board', second: 'Open the question' },
      { id: 'n7', group: 'look', kind: 'Stalled', title: 'agent-4107 holds a request and has made no progress for 1 h 20', line: 'search-rework', station: 'agent-4107', age: 80,
        waiters: ['agent-4102', 'agent-4101'],
        detail: 'It holds the request for the latency figures. No tool call is open. Its context room is at 92% after 2 compactions.',
        action: 'Open agent-4107', second: 'Write to agent-4107' },
      { id: 'n2', group: 'answer', kind: 'Decision', title: 'Drop the old ranking table after the cutover?', line: 'search-rework', station: 'agent-4101', age: 42,
        waiters: ['agent-4109'],
        detail: 'An open decision of the line, asked by its root. agent-4109 does the removal when you say yes.',
        action: 'Write your decision to agent-4101', second: 'Open the line' },
      { id: 'n4', group: 'unblock', kind: 'Your turn', title: 'agent-4104 waits for you in its pane', line: 'search-rework', station: 'agent-4104', age: 6,
        waiters: ['agent-4105'],
        detail: 'Its pane in Herdr (workspace 12, tab 4) shows a question that only you can answer there. Cairn cannot see what it asks.',
        action: 'Show in Herdr', second: 'Open agent-4104' },
      { id: 'n3', group: 'answer', kind: 'Sent to you', title: 'Request from agent-4131: read the migration plan for the order tables', line: 'orchard', station: 'agent-4131', age: 70,
        waiters: [],
        detail: 'agent-4131 sent you a request and waits for the reply before it continues.',
        action: 'Read and reply', second: 'Read and acknowledge' },
      { id: 'n5', group: 'unblock', kind: 'Your turn', title: 'agent-4152 waits for you in its pane', line: 'lantern', station: 'agent-4152', age: 25,
        waiters: [], detail: 'Its pane in Herdr (workspace 21, tab 1) shows a question that only you can answer there.',
        action: 'Show in Herdr', second: 'Open agent-4152' },
      { id: 'n6', group: 'unblock', kind: 'Your turn', title: 'agent-4171 waits for you in its pane', line: 'kestrel', station: 'agent-4171', age: 3,
        waiters: [], detail: 'Its pane in Herdr (workspace 23, tab 1) shows a question that only you can answer there.',
        action: 'Show in Herdr', second: 'Open agent-4171' },
      { id: 'n8', group: 'look', kind: 'Failed', title: '3 messages to agent-4165 could not be delivered', line: 'tidewater', station: 'agent-4165', age: 125,
        waiters: [], detail: 'All three failed for the same reason: the agent’s turn ended before it took them. The oldest is from agent-4162.',
        action: 'Open the 3 messages', second: 'Open agent-4165' },
      { id: 'n10', group: 'look', kind: 'Stalled', title: 'agent-4161 has 2 messages waiting and has not taken them for 50 min', line: 'tidewater', station: 'agent-4161', age: 50,
        waiters: [], detail: 'The agent is online and idle. Its pane does not show that it works.',
        action: 'Open agent-4161', second: 'Write to agent-4161' },
      { id: 'n9', group: 'look', kind: 'Handoff due', title: 'The root of search-rework has compacted 3 times and is due for a handoff', line: 'search-rework', station: 'agent-4101', age: 35,
        waiters: [], detail: 'The line allows 3 compactions for its root. agent-4101 reached that 35 min ago.',
        action: 'Write to agent-4101', second: 'Open the line' }
    ];
  }

  function baseQuota() {
    return [
      { account: 'claude-a', harness: 'claude', agents: 17, age: 2, windows: [
        { name: 'This week', left: 62, elapsed: 55, resets: 'in 3 d 4 h' }, { name: '5 hours', left: 35, elapsed: 56, resets: 'in 2 h 10 min' }] },
      { account: 'claude-b', harness: 'claude', agents: 9, age: 2, windows: [
        { name: 'This week', left: 91, elapsed: 12, resets: 'in 6 d 3 h' }] },
      { account: 'codex-a', harness: 'codex', agents: 15, age: 3, windows: [
        { name: 'This week', left: 48, elapsed: 83, resets: 'in 1 d 5 h' }] },
      { account: 'codex-b', harness: 'codex', agents: 8, age: 3, windows: [
        { name: 'This week', left: 12, elapsed: 26, resets: 'in 5 d 4 h', low: true }] },
      { account: 'agy-a', harness: 'agy', agents: 23, age: 4, windows: [
        { name: 'A window that the service could not name', left: 70, elapsed: null, resets: 'in 1 d 16 h', unnamed: true },
        { name: 'A window that the service could not name', left: 99, elapsed: null, resets: 'in 1 d 16 h', unnamed: true }] },
      { account: 'codex-c', harness: 'codex', agents: 0, stale: true, age: 11520, windows: [
        { name: 'This month', left: 100, elapsed: 28, resets: 'in 21 d' }] }
    ];
  }

  function baseLog() {
    return [
      ['14:27', 'landed', 'search-rework', 'agent-4106', 'Landed on trunk: runbook, first half', 'DEMO-421'],
      ['14:21', 'answered', 'billing-export', 'agent-4112', 'Reply to agent-4111: the CSV writer handles totals', null],
      ['14:12', 'completed', 'search-rework', 'agent-4108', 'Completed: review of the batch writer', 'DEMO-415'],
      ['14:05', 'landed', 'orchard', 'agent-4133', 'Landed on trunk: paging for the audit endpoint', 'DEMO-402'],
      ['13:55', 'completed', 'docs-refresh', 'agent-4123', 'Completed: chapter on upgrades', 'DEMO-388'],
      ['13:55', 'handoff', 'search-rework', 'agent-4101', 'The root reached its limit of 3 compactions', null],
      ['13:48', 'you', 'billing-export', 'agent-4111', 'You wrote to agent-4111: keep the old export until Friday', null],
      ['13:31', 'landed', 'lantern', 'agent-4153', 'Landed on trunk: dry run for the cleanup script', 'DEMO-377'],
      ['13:20', 'started', 'search-rework', 'agent-4108', 'agent-4108 came online', null],
      ['13:02', 'answered', 'search-rework', 'agent-4103', 'Reply to agent-4101: shadow traffic is set up', null],
      ['12:44', 'landed', 'billing-export', 'agent-4113', 'Landed on trunk: checkpoint file for the export', 'DEMO-433'],
      ['12:30', 'completed', 'billing-export', 'agent-4113', 'Completed: export keeps a checkpoint', 'DEMO-433'],
      ['12:02', 'compaction', 'search-rework', 'agent-4107', 'agent-4107 compacted for the second time', null],
      ['11:47', 'landed', 'orchard', 'agent-4132', 'Landed on trunk: shared cache in the importer', 'DEMO-395'],
      ['11:15', 'stopped', 'tidewater', 'agent-4168', 'agent-4168 stopped', null],
      ['10:58', 'landed', 'search-rework', 'agent-4102', 'Landed on trunk: batch writer for the index', 'DEMO-415'],
      ['10:40', 'answered', 'orchard', 'agent-4134', 'Reply to agent-4131: the totals migration is safe to rerun', null],
      ['10:12', 'completed', 'search-rework', 'agent-4104', 'Completed: grammar for quoted phrases', 'DEMO-418'],
      ['09:50', 'landed', 'docs-refresh', 'agent-4122', 'Landed on trunk: chapter on restores', 'DEMO-388'],
      ['09:31', 'started', 'billing-export', 'agent-4111', 'Line billing-export started with 6 agents', null],
      ['09:05', 'landed', 'kestrel', 'agent-4172', 'Landed on trunk: timeouts of the sync client', 'DEMO-361'],
      ['08:40', 'completed', 'docs-refresh', 'agent-4121', 'Completed: chapter on monitoring', 'DEMO-388'],
      ['07:58', 'landed', 'orchard', 'agent-4138', 'Landed on trunk: tests for the address normalizer', 'DEMO-390'],
      ['06:14', 'answered', 'lantern', 'agent-4154', 'Reply to agent-4152: the flags are removed', null],
      ['05:30', 'started', 'search-rework', 'agent-4101', 'Line search-rework started with 9 agents', null],
      ['03:12', 'landed', 'tidewater', 'agent-4162', 'Landed on trunk: thumbnail job can run twice', 'DEMO-352'],
      ['01:45', 'stopped', 'pumice', 'agent-4183', 'agent-4183 stopped', null],
      ['00:20', 'landed', 'orchard', 'agent-4139', 'Landed on trunk: changelog draft for release 9', 'DEMO-399']
    ].map(function (e) {
      /* The type of an entry is its own column, so the text does not repeat it. */
      var text = e[4].replace(/^(Landed on trunk|Completed): /, '');
      return { t: e[0], kind: e[1], line: e[2], station: e[3], text: text.charAt(0).toUpperCase() + text.slice(1), ref: e[5] };
    });
  }

  function baseMessages() {
    return [
      { t: '14:21', from: 'agent-4112', to: 'agent-4111', kind: 'response', line: 'billing-export', text: 'The CSV writer handles totals', state: 'read' },
      { t: '14:16', from: 'agent-4115', to: 'agent-4114', kind: 'request', line: 'billing-export', text: 'Which format do I write first?', state: 'not taken yet' },
      { t: '14:12', from: 'agent-4114', to: 'you', kind: 'request', line: 'billing-export', text: 'Which export format first: CSV or Parquet?', state: 'waits for you' },
      { t: '14:24', from: 'agent-4105', to: 'agent-4104', kind: 'request', line: 'search-rework', text: 'Parser interface for the ranking tests', state: 'not taken yet' },
      { t: '14:18', from: 'agent-4108', to: 'agent-4102', kind: 'response', line: 'search-rework', text: 'Review of the batch writer: two findings', state: 'read' },
      { t: '13:48', from: 'agent-4101', to: 'you', kind: 'request', line: 'search-rework', text: 'Drop the old ranking table after the cutover?', state: 'waits for you' },
      { t: '13:26', from: 'agent-4102', to: 'agent-4107', kind: 'request', line: 'search-rework', text: 'Latency figures for the new ranker', state: 'held for 1 h 20' },
      { t: '13:02', from: 'agent-4103', to: 'agent-4101', kind: 'response', line: 'search-rework', text: 'Shadow traffic is set up', state: 'read' },
      { t: '12:51', from: 'agent-4101', to: 'agent-4106', kind: 'notice', line: 'search-rework', text: 'The runbook needs a section on going back', state: 'read' },
      { t: '13:40', from: 'agent-4122', to: 'agent-4121', kind: 'notice', line: 'docs-refresh', text: 'Backups chapter: half done', state: 'read' },
      { t: '13:20', from: 'agent-4131', to: 'you', kind: 'request', line: 'orchard', text: 'Read the migration plan for the order tables', state: 'waits for you' },
      { t: '12:25', from: 'agent-4162', to: 'agent-4165', kind: 'request', line: 'tidewater', text: 'Check the thumbnail sizes after the change', state: 'failed' }
    ];
  }

  function build(state) {
    var d = {
      state: state || 'normal', now: NOW, shiftStart: '06:30',
      observed: {
        store: { age: 2, status: 'ok' }, panes: { age: 5, status: 'ok' },
        windows: { age: 3, status: 'ok' }, quota: { age: 140, status: 'ok' }
      },
      lines: JSON.parse(JSON.stringify(LINES)), stations: baseStations(), needs: baseNeeds(), oldNeeds: 60,
      burn: { total: 459, parts: [['claude', 212], ['codex', 148], ['agy', 96], ['local', 3]] },
      quota: baseQuota(), log: baseLog(), messages: baseMessages(), offline: { 'search-rework': 2, 'docs-refresh': 5 }
    };

    if (state === 'hundred') {
      d.lines.push({ id: 'granite', kind: 'project' }, { id: 'harbor', kind: 'project' }, { id: 'juniper', kind: 'project' }, { id: 'osprey', kind: 'project' });
      d.stations = d.stations
        .concat(projectLine('granite', 'w26', 4201, 14, { working: 6, needs: 1, finished: 1 }, 71))
        .concat(projectLine('harbor', 'w27', 4221, 11, { working: 5, stalled: 1 }, 83))
        .concat(projectLine('juniper', 'w28', 4241, 8, { working: 3, finished: 1 }, 97))
        .concat(projectLine('osprey', 'w29', 4261, 3, { working: 1 }, 101));
      d.needs.push(
        { id: 'n11', group: 'unblock', kind: 'Your turn', title: 'agent-4201 waits for you in its pane', line: 'granite', station: 'agent-4201', age: 11, waiters: [],
          detail: 'Its pane in Herdr (workspace 26, tab 1) shows a question that only you can answer there.', action: 'Show in Herdr', second: 'Open agent-4201' },
        { id: 'n12', group: 'look', kind: 'Stalled', title: 'agent-4221 has 2 messages waiting and has not taken them for 38 min', line: 'harbor', station: 'agent-4221', age: 38, waiters: [],
          detail: 'The agent is online and idle. Its pane does not show that it works.', action: 'Open agent-4221', second: 'Write to agent-4221' });
      d.lines = d.lines.filter(function (l) { return !/^(sable|thistle|umber)$/.test(l.id); });
      d.stations = d.stations.filter(function (s) { return !/^(sable|thistle|umber)$/.test(s.line); }).filter(function (s) { return !(s.line === 'meadow' && +s.id.slice(6) > 4304); });
      d.quota[0].agents = 24; d.quota[2].agents = 21; d.quota[4].agents = 31; d.quota[3].agents = 13; d.quota[1].agents = 11;
    }

    if (state === 'empty') {
      d.lines = [{ id: 'orchard', kind: 'project' }, { id: 'lantern', kind: 'project' }, { id: 'pumice', kind: 'project' }];
      d.stations = projectLine('orchard', 'w20', 4131, 7, {}, 11).concat(projectLine('lantern', 'w21', 4152, 4, {}, 23)).concat(projectLine('pumice', 'w24', 4181, 1, {}, 53));
      d.stations.forEach(function (s) { if (s.ctx.known && s.ctx.pct > 80) { s.ctx.pct = 61; } });
      d.needs = []; d.oldNeeds = 0; d.log = []; d.messages = []; d.offline = {};
      d.quota.forEach(function (q) { q.agents = q.harness === 'claude' ? 3 : q.stale ? 0 : 3; if (q.windows[0].low) { q.windows[0].left = 54; q.windows[0].low = false; } });
    }

    if (state === 'none') {
      d.stations = []; d.messages = []; d.offline = { 'search-rework': 11, 'docs-refresh': 9, 'billing-export': 6 };
      d.lines = d.lines.filter(function (l) { return l.kind === 'campaign'; });
      d.needs = d.needs.filter(function (n) { return n.id === 'n3' || n.id === 'n8'; });
      d.needs.forEach(function (n) { n.age += 600; n.waiters = []; });
      d.log = d.log.filter(function (e) { return e.t < '03:30'; }).concat([{ t: '03:40', kind: 'stopped', line: 'orchard', station: 'agent-4139', text: 'The last agent stopped: agent-4139', ref: null }]);
      d.log.sort(function (a, b) { return a.t < b.t ? 1 : -1; });
      d.quota.forEach(function (q) { q.agents = 0; });
    }

    if (state === 'stale') {
      d.observed.store = { age: 252, status: 'lost', at: '14:26' };
      d.observed.panes = { age: 255, status: 'lost', at: '14:26' };
      d.observed.windows = { age: 254, status: 'lost', at: '14:26' };
    }

    if (state === 'degraded') {
      d.observed.panes = { age: 1680, status: 'failed', at: '14:02', error: 'Herdr did not answer' };
      d.observed.quota = { age: 5400, status: 'failed', at: '13:00', error: 'The usage service did not answer' };
      d.stations.forEach(function (s, i) {
        /* Without the pane read the page has only what each agent reported itself:
           busy or idle. "Needs you" and "finished" cannot be told apart from idle. */
        s.paneState = s.state;
        if (s.state === 'needs' || s.state === 'finished') { s.state = 'idle'; }
        s.selfReported = true;
        if (i % 7 === 3) { s.ctx = { known: false, reason: 'The record of this session could not be opened' }; }
      });
      d.needs = d.needs.filter(function (n) { return n.kind !== 'Your turn'; });
      d.quota.forEach(function (q) { q.unreadable = true; });
    }
    return d;
  }

  window.SFU = { build: build, states: [
    ['normal', 'Normal day'], ['empty', 'Nothing to report'], ['stale', 'Connection lost'],
    ['degraded', 'Two sources failed'], ['hundred', '100 agents'], ['none', 'No agents online']] };
})();
