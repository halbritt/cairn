"""Opt-in native custom-tool checks; no model calls, only a disposable Cairn API."""
import json
from pathlib import Path
import subprocess
import uuid

from check_ordinary_citations import check_harness as check_citations
from check_note_transport import check_opencode_session, operator
from check_failure_retrieval import check_harness as check_failure_signatures
from check_literal_retrieval import check_harness as check_literals
from check_entities import check_harness as check_entities
from check_advisory_conflicts import check_harness as check_advisory_conflicts
from check_opencode_unicode import check as check_unicode
from check_native_history import check as check_history
from check_native_assessments import check as check_assessments
from check_recent_file_session import check as check_recent_files
from check_opencode_retrieval import check_presentation as check_retrieval_presentation, check_store as check_retrieval_store
from check_opencode_scope import check as check_scope, check_capture


def check_search_budget(invoke, settings_path, settings, root):
    """Exercise adapter presentation boundaries with a scripted CLI, no store."""
    fixture = root / 'budget-response.json'
    arguments = root / 'budget-arguments.json'
    executable = root / 'budget-cli'
    executable.write_text('#!/usr/bin/python3\nimport json, pathlib, sys\n'
        + f'pathlib.Path({str(arguments)!r}).write_text(json.dumps(sys.argv[1:]))\n'
        + f'print(pathlib.Path({str(fixture)!r}).read_text())\n')
    executable.chmod(0o700)
    handles = dict(request_id=str(uuid.uuid4()), receipt_id=str(uuid.uuid4()), handle=str(uuid.uuid4()))
    view = dict(schema='cairn.agent-search/1', selected=[dict(body='日本語 😀 "quoted"\n\\ literal \u2028')],
                index=[dict(summary='source 日本語', pull_arguments=handles)], source_seal='unchanged', bytes_remaining=0)
    def reply(value):
        fixture.write_text(json.dumps(dict(schema='cairn.response/1', ok=True, data=value), ensure_ascii=True))
    try:
        settings_path.write_text(json.dumps(dict(settings, executable=str(executable), tokens=32000, max_tokens=32000)))
        reply(view)
        result = invoke('search', dict(query='fixture', available_tokens=32000, memory_budget_bytes=2000))
        assert result['selected'] == view['selected'] and result['index'][0]['pull_arguments'] == handles
        assert result['source_seal'] == 'unchanged' and 'pull_command' not in result['index'][0]
        args = json.loads(arguments.read_text())
        assert args[args.index('--tokens') + 1] == '32000'
        assert args[args.index('--memory-budget-bytes') + 1] == '2000'
        # Exact final serialized UTF-8 length includes native schema/metadata and escaping.
        size = len(json.dumps(result, ensure_ascii=False, separators=(',', ':')).encode())
        assert size >= 256
        assert invoke('search', dict(query='fixture', memory_budget_bytes=size)) == result
        invoke('search', dict(query='fixture', memory_budget_bytes=size - 1), 'BUDGET_REFUSED')
        invoke('search', dict(query='fixture', available_tokens=size - 1), 'BUDGET_REFUSED')
        # CLI data alone fits: the adapter must still charge its presentation fields.
        assert len(json.dumps(view, ensure_ascii=False, separators=(',', ':')).encode()) < size
        invoke('search', dict(query='fixture', memory_budget_bytes=size,
                              entities=[dict(kind='file', name='extra日本語.go')]), 'BUDGET_REFUSED')
        view['index'][0]['pull_command'] = 'unused shell command'
        reply(view)
        assert invoke('search', dict(query='fixture')) == result
        assert '--memory-budget-bytes' not in json.loads(arguments.read_text())
        for invalid in (None, True, '2000', 255, 0, -1, 256.5, 1000001, 32001):
            arguments.unlink()
            invoke('search', dict(query='fixture', memory_budget_bytes=invalid), 'INVALID_REQUEST')
            assert not arguments.exists(), invalid
            arguments.write_text('[]')
        invoke('search', dict(query='fixture', available_tokens=1000, memory_budget_bytes=1001), 'INVALID_REQUEST')
        invoke('search', dict(query='fixture', available_tokens=32001, memory_budget_bytes=1000), 'INVALID_REQUEST')
        # Native query metadata must fit alongside the server's remaining pull allowance.
        long_entities = [dict(kind='file', name=f'{i:02d}' + 'a' * 507 + '.go') for i in range(16)]
        shared = dict(view, bytes_remaining=10000)
        reply(shared)
        legacy = invoke('search', dict(query='fixture', entities=long_entities))
        native_size = len(json.dumps(legacy, ensure_ascii=False, separators=(',', ':')).encode())
        assert native_size < 12000 < native_size + shared['bytes_remaining']
        invoke('search', dict(query='fixture', entities=long_entities,
                              available_tokens=32000, memory_budget_bytes=12000), 'BUDGET_REFUSED')
        reply(dict(view, bytes_remaining=321))
        expected = invoke('search', dict(query='fixture'))
        size = len(json.dumps(expected, ensure_ascii=False, separators=(',', ':')).encode())
        assert invoke('search', dict(query='fixture', memory_budget_bytes=size + 321)) == expected
        invoke('search', dict(query='fixture', memory_budget_bytes=size + 320), 'BUDGET_REFUSED')
        for invalid in (None, True, -1, 0.5, '321', 9007199254740992):
            reply(dict(view, bytes_remaining=invalid))
            invoke('search', dict(query='fixture', memory_budget_bytes=2000), 'BUDGET_REFUSED')
        missing = dict(view)
        del missing['bytes_remaining']
        reply(missing)
        invoke('search', dict(query='fixture', memory_budget_bytes=2000), 'BUDGET_REFUSED')
        # Convenience text cannot replace any member of the usable structured handle.
        for key in handles:
            broken = json.loads(json.dumps(view))
            del broken['index'][0]['pull_arguments'][key]
            reply(broken)
            invoke('search', dict(query='fixture', memory_budget_bytes=2000), key)
        print('OpenCode separate allowance: forwarding, defaults, complete handles, UTF-8 and exact presentation boundary verified')
    finally:
        settings_path.write_text(json.dumps(settings))


def check(binary, root, environment, opencode, claim, support):
    check_recent_files(binary, root, environment, opencode)
    work = root / 'opencode-tools'
    work.mkdir()
    installed = subprocess.run([binary, 'opencode-install', '--project', str(work),
        '--socket', str(root / 'api.sock'), '--token-file', str(root / 'hosted-agent.token'),
        '--repo', 'fixture:socket', '--tokens', '64000', '--task-phase', 'validation'], env=environment, capture_output=True,
        text=True, check=True, timeout=15)
    assert json.loads(installed.stdout)['ok'] is True
    settings_path = work / '.opencode/cairn.json'
    settings = json.loads(settings_path.read_text())
    # Native tool debugging needs a model catalog entry, but never invokes it.
    config = dict(model='fixture/probe', provider={'fixture': {
        'npm': '@ai-sdk/openai-compatible', 'name': 'No-model fixture',
        'options': {'baseURL': 'http://127.0.0.1:1/v1', 'apiKey': 'unused'},
        'models': {'probe': {'name': 'Probe'}}}}, permission={'*': 'deny'})
    for name in ('search', 'prepare_note', 'pull', 'pull_evidence', 'remember', 'edit', 'history', 'assess', 'assessments'):
        config['permission']['cairn_' + name] = 'allow'
    config_path = work / 'opencode.json'
    config_path.write_text(json.dumps(config))
    env = {key: environment[key] for key in ('PATH', 'LANG') if key in environment}
    for key, folder in [('HOME', 'home'), ('XDG_CONFIG_HOME', 'config'),
                        ('XDG_CACHE_HOME', 'cache'), ('XDG_DATA_HOME', 'data'), ('XDG_STATE_HOME', 'state')]:
        directory = work / folder
        directory.mkdir()
        env[key] = str(directory)
    env.update(OPENCODE_CONFIG=str(config_path), OPENCODE_DISABLE_AUTOUPDATE='true',
               OPENCODE_DISABLE_MODELS_FETCH='true', OPENCODE_DISABLE_DEFAULT_PLUGINS='true', CAIRN_DATABASE_URL='host=/absent-native-tool-db dbname=denied')

    def invoke(name, args, error=None):
        result = subprocess.run([opencode, 'debug', 'agent', 'build', '--pure', '--tool', 'cairn_' + name,
                                 '--params', json.dumps(args)], cwd=work, env=env, capture_output=True,
                                text=True, timeout=60)
        if error:
            assert result.returncode != 0 and error in result.stderr + result.stdout, (name, result.stderr, result.stdout)
            return
        assert result.returncode == 0, (name, result.stderr, result.stdout)
        tool_result = json.loads(result.stdout)['result']
        output = tool_result['output']
        if tool_result.get('metadata', {}).get('truncated'):
            # OpenCode retains large tool responses in its own output artifact.
            # The test reads only that isolated fixture's reported full output.
            path = Path(tool_result['metadata']['outputPath']).resolve()
            assert path.is_relative_to(Path(env['XDG_DATA_HOME']).resolve())
            output = path.read_text()
        return json.loads(output)

    check_search_budget(invoke, settings_path, settings, root)
    modules = next(p for p in (settings_path.parent / 'node_modules', Path(env['XDG_CONFIG_HOME']) / 'opencode/node_modules')
                   if (p / '@opencode-ai/plugin/package.json').is_file())
    subprocess.run(['node', Path(__file__).with_name('check_opencode_memory_writes.mjs'), binary, modules],
                   env=env, check=True, timeout=60)
    check_retrieval_presentation(invoke, settings_path, settings, root)
    check_retrieval_store(invoke, binary, environment, settings_path, settings)
    check_scope(binary, environment, invoke, settings_path, settings, root / 'opencode-scope.json')
    check_capture(binary, environment, invoke, settings_path, settings, root / 'opencode-capture-scope.json')
    check_unicode(invoke, opencode, root / 'opencode-unicode', settings_path, settings)
    # Large debug input produced incomplete stdout; normal-session capture is
    # checked below. Seed this output-budget fixture through the operator CLI.
    large_history = operator(binary, environment, 'create', dict(request_id=str(uuid.uuid4()), draft=dict(
        kind='note', body='z' * 65536, scope=dict(repo='fixture:socket', task_id='*', run_id='*'),
        sensitivity='shareable', claim_type='self')))
    assessment_receipt = check_assessments(invoke, support)
    check_history(invoke, large_history['record_id'])
    check_citations(invoke, support)
    check_entities(lambda name, args: invoke(name.removeprefix("cairn_"), args))
    check_advisory_conflicts(lambda name, args: invoke(name.removeprefix("cairn_"), args), binary, environment)
    check_literals(lambda name, args: invoke(name.removeprefix("cairn_"), args))
    check_failure_signatures(lambda name, args: invoke(name.removeprefix("cairn_"), args), binary, environment)
    marker = 'nativeopencode' + uuid.uuid4().hex
    capture = dict(request_id=str(uuid.uuid4()), body='Earlier setup context. ' * 30 + marker + ': selected lesson $(literal)',
                   kind='lesson', shareable=True, pins=dict(task_phase='validation'))
    saved = invoke('remember', capture)
    assert set(saved) == {'record_id', 'version', 'request_id'} and saved['version'] == 1
    assert invoke('remember', capture) == saved
    invoke('remember', dict(capture, body='different payload'), 'IDEMPOTENCY_CONFLICT')
    invoke('remember', dict(capture, pins=dict(task_phase='implementation')), 'IDEMPOTENCY_CONFLICT')
    local_args = dict(request_id=str(uuid.uuid4()), body=capture['body'])
    for invalid in ({'shareable': 'false'}, {'shareable': 0}, {'shareable': None},
                    {'kind': 7}, {'body': [capture['body']]}, {'unexpected': True},
                    {'pins': {'task_phaze': 'validation'}}, {'pins': {'task_phase': 7}},
                    {'pins': {'task_phase': '*'}}, {'pins': None}):
        invoke('remember', dict(local_args, **invalid), 'INVALID_REQUEST')
    # The refused calls did not reserve the UUID or create a different draft.
    local = invoke('remember', local_args)
    local_record = json.loads(subprocess.run([binary, 'get', local['record_id']], env=environment,
                             capture_output=True, text=True, check=True, timeout=15).stdout)['data']
    assert local_record['kind'] == 'note' and local_record['sensitivity'] == 'local'
    assert not local_record.get('pins'), local_record
    for context in ({}, {'task_phase': 'implementation'}):
        settings_path.write_text(json.dumps(dict(settings, context=context)))
        assert not invoke('search', dict(query=marker))['index']
    settings_path.write_text(json.dumps(settings))
    declared = invoke('search', dict(query=marker, context={'task_phase': 'validation'}))
    assert [e['record_id'] for e in declared['index']] == [saved['record_id']]
    invoke('search', dict(query=marker, context={'task_phase': 'implementation'}), 'conflicts with configured context')
    settings_path.write_text(json.dumps(dict(settings, context={})))
    declared = invoke('search', dict(query=marker, context={'task_phase': 'validation'}))
    assert [e['record_id'] for e in declared['index']] == [saved['record_id']]
    assert invoke('pull', declared['index'][0]['pull_arguments'])['selection']['record']['pins'] == capture['pins']
    assert not invoke('search', dict(query=marker))['index']
    assert not invoke('search', dict(query=marker, context={'task_phase': 'implementation'}))['index']
    for invalid in ({'task_phaze': 'validation'}, {'task_phase': 7}, {'task_phase': '*'}, {'revision': 'main'}, {'binding': 'wrong-field'}):
        invoke('search', dict(query=marker, context=invalid), 'INVALID_REQUEST')
    pins = dict(revision='a' * 40, workspace_sha256='b' * 64, task_class='repair',
                task_phase='validation', binding_id='native-fixture', capability_id='source-review')
    assert invoke('search', dict(query=marker, context=pins))['context'] == pins
    fixed = {('binding' if k == 'binding_id' else 'capability' if k == 'capability_id' else k): v for k, v in pins.items()}
    settings_path.write_text(json.dumps(dict(settings, context=fixed)))
    assert invoke('search', dict(query=marker, context={}))['context'] == pins
    for key in pins:
        invoke('search', dict(query=marker, context={key: 'c' * len(pins[key])}), 'conflicts with configured context')
    settings_path.write_text(json.dumps(settings))
    first = invoke('search', dict(query=marker))
    second = invoke('search', dict(query=marker))

    limited = invoke('search', dict(query=marker, available_tokens=8000))
    assert limited['available_tokens'] == 8000 and limited['optional_limit'] == 800
    assert len(json.dumps(limited, ensure_ascii=False, separators=(',', ':')).encode()) <= 8000
    assert limited['bytes_remaining'] < 8000
    assert [entry['record_id'] for entry in limited['index']] == [saved['record_id']]
    limited_pull = invoke('pull', limited['index'][0]['pull_arguments'])
    assert limited_pull['selection']['record']['body'] == capture['body']
    assert invoke('pull', limited['index'][0]['pull_arguments']) == limited_pull
    assert invoke('search', dict(query=marker))['available_tokens'] == settings['tokens']
    for invalid in (0, -1, 255, 1000001, 300.5, '8000', True, None):
        invoke('search', dict(query=marker, available_tokens=invalid), 'INVALID_REQUEST')
    enlarged = invoke('search', dict(query=marker, available_tokens=160000, memory_budget_bytes=160000))
    assert enlarged['available_tokens'] == 160000
    assert enlarged['memory_budget']['schema'] == 'cairn.memory-budget/1'
    assert enlarged['bytes_remaining'] <= 24000
    invoke('search', dict(query=marker, available_tokens=256), 'BUDGET_REFUSED')
    budgeted = invoke('search', dict(query=marker, available_tokens=32000, memory_budget_bytes=5000))
    assert budgeted['available_tokens'] == 32000 and budgeted['optional_limit'] == 3200
    assert budgeted['memory_budget'] == dict(schema='cairn.memory-budget/1', bytes=5000)
    assert len(json.dumps(budgeted, ensure_ascii=False, separators=(',', ':')).encode()) <= 5000
    entry = next(e for e in budgeted['index'] if e['record_id'] == saved['record_id'])
    assert 'pull_command' not in entry and set(entry['pull_arguments']) == {'request_id', 'receipt_id', 'handle'}
    budget_pull = invoke('pull', entry['pull_arguments'])
    assert budget_pull['selection']['record']['body'] == capture['body']
    assert sum(len(json.dumps(v, ensure_ascii=False, separators=(',', ':')).encode())
               for v in (budgeted, budget_pull)) <= 5000
    assert invoke('pull', entry['pull_arguments']) == budget_pull
    print('Native OpenCode searches honor separate allowances, preserve defaults, and share bounded pull retries')

    fallback = invoke('search', dict(query=marker, semantic=True))
    assert fallback['status'] == 'DEGRADED_NO_EMBEDDINGS'
    assert fallback['discovery']['state'] == 'unavailable'
    assert [e['record_id'] for e in fallback['index']] == [saved['record_id']]
    invoke('search', dict(browse=True, semantic=True), 'cannot be combined')
    assert first['schema'] == 'cairn.opencode-search/1'
    for view in (first, second):
        assert view['context']['task_phase'] == 'validation' and view['source_schema'] == 'cairn.semantic/17'
        assert view['scope']['repo'] == settings['repo']
        assert view['scope']['task_id'] == 'opencode/' + view['scope']['run_id']
        assert view['scope']['run_id'].startswith('ses_')
        assert [e['record_id'] for e in view['index']] == [saved['record_id']]
        assert 'pull_command' not in view['index'][0]
        assert local['record_id'] not in json.dumps(view)
        assert view['destination'] == dict(name='hosted', allow_local=False)
    assert first['scope'] != second['scope']
    for args in ({}, {'query': ' '}, {'query': marker, 'browse': True}, {'browse': 'true'}):
        invoke('search', args, 'INVALID_REQUEST')
    browse = invoke('search', dict(browse=True))
    assert browse['scope']['repo'] == settings['repo'] and browse['destination'] == first['destination']
    assert local['record_id'] not in json.dumps(browse)
    browsed = next(entry for entry in browse['index'] if entry['record_id'] == saved['record_id'])
    assert invoke('pull', browsed['pull_arguments'])['selection']['record']['body'] == capture['body']
    ranked_page = invoke('search', dict(query=marker, offset=0))
    assert ranked_page['page'] == dict(offset=0) and ranked_page['source_schema'] == 'cairn.semantic/17'
    assert [e['record_id'] for e in ranked_page['index']] == [e['record_id'] for e in first['index']]
    assert invoke('pull', ranked_page['index'][0]['pull_arguments'])['selection']['record']['body'] == capture['body']
    ranked_end = invoke('search', dict(query=marker, offset=10000, semantic=True))
    assert ranked_end['page'] == dict(offset=10000) and ranked_end['index'] == []
    assert ranked_end['discovery']['state'] == 'unavailable'
    end_page = invoke('search', dict(browse=True, offset=10000))
    assert end_page['browse'] == dict(offset=10000) and end_page['index'] == []
    for args in ({'query': marker, 'offset': -1}, {'browse': True, 'offset': -1}, {'browse': True, 'offset': '1'}):
        invoke('search', args, 'INVALID_REQUEST')
    pull = first['index'][0]['pull_arguments']
    expanded = invoke('pull', pull)
    assert invoke('pull', pull) == expanded
    record = expanded['selection']['record']
    assert record['body'] == capture['body'] and record['class'] == 'A'
    assert record['pins'] == capture['pins']
    assert record['witness'] == 'testimony' and record['observed_writer'] == 'agent:hosted-capture'
    location = first['index'][0]['summary_span']
    assert location['offset'] > 160
    partial_args = dict(pull, request_id=str(uuid.uuid4()), span=location)
    for bad in ({'offset': '0', 'length': 8}, {'offset': 0, 'length': 0}, {'offset': 0, 'length': 8, 'unknown': True}):
        invoke('pull', dict(partial_args, span=bad), 'INVALID_REQUEST')
    partial = invoke('pull', partial_args)
    assert partial['span']['body'] == capture['body'][location['offset']:location['offset']+location['length']]
    assert marker in partial['span']['body'] and partial['selection']['record']['body'] == ''
    assert partial['span']['total_bytes'] == len(capture['body'].encode()) and partial['credits_remaining'] == 2
    assert invoke('pull', partial_args) == partial
    invoke('pull', dict(partial_args, span=dict(offset=1, length=8)), 'IDEMPOTENCY_CONFLICT')
    draft = {key: record[key] for key in ('kind', 'body', 'scope', 'claim_type', 'sensitivity',
             'pins', 'relations', 'attributed_producer', 'attempt_id', 'result_ref') if key in record}
    draft['body'] = marker + ': corrected selected lesson'
    edit = dict(request_id=str(uuid.uuid4()), record_id=record['record_id'], expected_version=record['version'], draft=draft)
    revised = invoke('edit', edit)
    assert revised == dict(record_id=record['record_id'], version=2, request_id=edit['request_id'])
    assert invoke('edit', edit) == revised
    invoke('edit', dict(edit, request_id=str(uuid.uuid4())), 'VERSION_CONFLICT')
    invoke('pull', dict(pull, request_id=str(uuid.uuid4())), 'STALE_HANDLE')
    invoke('pull', partial_args, 'STALE_HANDLE')
    fresh = invoke('search', dict(query=marker))
    current = invoke('pull', fresh['index'][0]['pull_arguments'])['selection']['record']
    assert current['body'] == draft['body'] and current['version'] == 2
    body_edit = dict(request_id=str(uuid.uuid4()), record_id=record['record_id'], expected_version=2,
                     body=marker + ': body-only revision')
    revised_body = invoke('edit', body_edit)
    assert revised_body == dict(record_id=record['record_id'], version=3, request_id=body_edit['request_id'])
    assert invoke('edit', body_edit) == revised_body
    invoke('edit', dict(body_edit, body='changed intent'), 'IDEMPOTENCY_CONFLICT')
    invoke('edit', dict(body_edit, request_id=str(uuid.uuid4())), 'VERSION_CONFLICT')
    invoke('edit', dict(body_edit, draft=draft), 'INVALID_REQUEST')
    fresh_body = invoke('search', dict(query=marker))
    revised_record = invoke('pull', fresh_body['index'][0]['pull_arguments'])['selection']['record']
    assert revised_record['body'] == body_edit['body'] and revised_record['version'] == 3
    for field in ('kind', 'scope', 'sensitivity', 'claim_type', 'pins'):
        assert revised_record[field] == current[field]
    evidence_view = invoke('search', dict(query='socket'))
    claim_entry = next(entry for entry in evidence_view['index'] if entry['record_id'] == claim['record_id'])
    invoke('pull', claim_entry['pull_arguments'])
    evidence_args = dict(claim_entry['pull_arguments'], request_id=str(uuid.uuid4()),
                         evidence_id=support['evidence_id'], expected_sha256=support['sha256'])
    evidence = invoke('pull_evidence', evidence_args)
    assert evidence['evidence']['body'] == 'explicit supporting socket evidence'
    assert invoke('pull_evidence', evidence_args) == evidence
    span_args = dict(evidence_args, request_id=str(uuid.uuid4()), span=dict(offset=9, length=10))
    for bad_span in ({'offset': 0, 'length': 0}, {'offset': '0', 'length': 10},
                     {'offset': 0, 'length': 10, 'unknown': True}):
        invoke('pull_evidence', dict(span_args, span=bad_span), 'INVALID_REQUEST')
    span = invoke('pull_evidence', span_args)
    assert span['span']['body'] == 'supporting' and span['span']['total_bytes'] == len('explicit supporting socket evidence')
    assert span['evidence']['body'] == '' and span['evidence']['sha256'] == support['sha256']
    assert span['credits_remaining'] == 1 and invoke('pull_evidence', span_args) == span
    invoke('pull_evidence', dict(span_args, span=dict(offset=0, length=10)), 'IDEMPOTENCY_CONFLICT')
    foreign_draft = dict(draft, scope=dict(repo='outside-fixture', task_id='*', run_id='*'))
    invoke('edit', dict(edit, draft=foreign_draft, request_id=str(uuid.uuid4())), 'AUTHORITY_DENIED')
    check_opencode_session(opencode, root / 'opencode-note-limit', settings, binary, environment)
    settings_path.write_text(json.dumps(dict(settings, repo='outside-fixture')))
    invoke('search', dict(query=marker), 'AUTHORITY_DENIED')
    invoke('history', dict(record_id=record['record_id']), 'AUTHORITY_DENIED')
    settings_path.write_text(json.dumps(settings))
    config['permission']['cairn_search'] = 'deny'
    config['permission']['cairn_history'] = 'deny'
    config['permission']['cairn_assessments'] = 'deny'
    config['permission']['cairn_assess'] = 'deny'
    config_path.write_text(json.dumps(config))
    invoke('search', dict(query=marker), 'disabled')
    invoke('history', dict(record_id=record['record_id']), 'disabled')
    invoke('assessments', dict(receipt_id=assessment_receipt), 'disabled')
    invoke('assess', dict(receipt_id=assessment_receipt, request_id=str(uuid.uuid4()), expected_version=2,
                         task_outcome='unknown', failure_domain='unknown', failure_kind='',
                         method='permission-check/1', evidence_ids=[], reason='This review must not be written.'), 'disabled')
    print('Native OpenCode session scope, validated capture/edit, exact body/evidence pulls, retries, hosted filtering and permission/refusal paths pass without model calls')
