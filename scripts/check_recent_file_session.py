"""Native V2 read-to-memory retrieval, permissions and retry checks."""
import hashlib
import json
from pathlib import Path
import subprocess
import uuid

from opencode_v2_fixture import NativeOpenCode


def check(binary, root, environment, opencode):
    output = root / 'recent-file-session'
    output.mkdir(mode=0o700)
    client = [binary, 'agent', '--socket', str(root / 'api.sock'),
              '--token-file', str(root / 'hosted-agent.token')]
    marker = 'recentfiles' + uuid.uuid4().hex
    name = marker + '.go'
    refs = [dict(kind='file', name=name)]
    result = subprocess.run([*client, 'remember', '--repo', 'fixture:socket', '--shareable',
                             '--entity-file', name, 'Check every known applicability mismatch first.'],
                            env=environment, capture_output=True, text=True, check=True, timeout=15)
    saved = json.loads(result.stdout)['data']
    source = Path(__file__).resolve().parents[1] / 'integrations/opencode'
    binary = str(Path(binary).resolve())
    mounts = [] if Path(binary).is_relative_to(root) else [(binary, binary, 'ro')]
    reports = []
    for case in ('baseline', 'enabled', 'search-denied', 'scope-denied', 'read-denied'):
        work = output / case
        work.mkdir()
        subprocess.run(['git', 'init', '-q', str(work)], check=True, timeout=10)
        (work / name).write_text('package fixture\n')
        (work / 'second.go').write_text('package fixture\n')
        subprocess.run([binary, 'opencode-install', '--project', str(work), '--socket', str(root / 'api.sock'),
                        '--token-file', str(root / 'hosted-agent.token'), '--repo', 'fixture:socket'],
                       env=environment, capture_output=True, text=True, check=True, timeout=15)
        query = 'unmatched' + uuid.uuid4().hex
        calls = [('read', 'read', dict(path=str(work / name))),
                 ('search', 'cairn_search', dict(query=query, offset=0))]
        if case == 'enabled':
            calls.extend([
                ('pull', 'cairn_pull', {'$tool_result': ['search', 'index', 0, 'pull_arguments']}),
                ('read-second', 'read', dict(path=str(work / 'second.go'))),
                ('retry', 'cairn_search', dict(query=query, offset=0,
                                              entities={'$tool_result': ['search', 'query_entities']},
                                              request_id={'$tool_result': ['search', 'request_id']})),
                ('no-hints', 'cairn_search', dict(query=query, entities=[])),
                ('capture', 'cairn_remember', dict(request_id=str(uuid.uuid4()),
                                                 body='Selected session note ' + marker, shareable=True)),
            ])
        permissions = {'*': 'deny', 'read': 'deny' if case == 'read-denied' else 'allow',
                       'cairn_search': 'deny' if case == 'search-denied' else 'allow',
                       'cairn_pull': 'allow', 'cairn_remember': 'allow'}
        if case == 'scope-denied':
            permissions['cairn_search'] = {'*': 'allow', 'fixture:socket': 'deny'}
        fixture = NativeOpenCode(opencode, root, work, permissions, binds=mounts)
        if case != 'baseline':
            (work / '.opencode/tools/cairn-recent-files.ts').write_bytes((source / 'recent-files.ts').read_bytes())
            (work / '.opencode/plugins/cairn-recent-files.ts').write_bytes((source / 'recent-files-v2.ts').read_bytes())
        denied = [tool for tool in ('read', 'cairn_search') if permissions[tool] == 'deny']
        report = fixture.run(calls, unadvertised=denied)
        (work / 'result.json').write_text(json.dumps(report, indent=2) + '\n')
        assert report['requests'] == len(calls) + 1, (case, report['requests'])
        results = report['results']
        if case == 'read-denied':
            assert results['read']['status'] == 'error' and 'read' not in report['declared'], results['read']
        if case == 'search-denied':
            assert 'cairn_search' not in report['declared']
            assert 'No tool named' in results['search']['error'], results['search']
            assert saved['record_id'] not in results['search']['error']
        elif case == 'scope-denied':
            assert 'cairn_search' in report['declared']
            assert results['search']['error'] == 'Permission denied: cairn_search', results['search']
            assert saved['record_id'] not in results['search']['error']
        else:
            first = json.loads(results['search']['output'])
            assert first['query_entities'] == (refs if case == 'enabled' else []), (case, first)
            assert [e['record_id'] for e in first['index']] == ([saved['record_id']] if case == 'enabled' else []), (case, first)
        if case == 'enabled':
            assert json.loads(results['pull']['output'])['selection']['record']['record_id'] == saved['record_id']
            retry = json.loads(results['retry']['output'])
            assert retry['receipt_id'] == first['receipt_id'] and retry['query_entities'] == refs
            assert not json.loads(results['no-hints']['output'])['index']
            captured = json.loads(results['capture']['output'])
            history = subprocess.run([*client, 'history'], env=environment,
                                     input=json.dumps(dict(record_id=captured['record_id'], version=1)),
                                     capture_output=True, text=True, check=True, timeout=15)
            assert not json.loads(history.stdout)['data']['versions'][0].get('entities')
        reports.append(dict(case=case, main_requests=report['requests'], inference_calls=0, passed=True))
    report = dict(schema='cairn.recent-file-session-check/1',
                  opencode_sha256=hashlib.sha256(Path(opencode).read_bytes()).hexdigest(), cases=reports)
    (output / 'report.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report))
