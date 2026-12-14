"""Installed V2 file hints, permissions, retries and session isolation."""
import argparse
import hashlib
import json
from pathlib import Path
import stat
import subprocess
import tempfile
import uuid

from fixture_sandbox import sandbox_command
from opencode_v2_fixture import NativeOpenCode, built_cairn, native_opencode


MEMORY = {f'cairn_{name}' for name in ('search', 'prepare_note', 'history', 'assessments', 'assess',
                                      'pull', 'pull_evidence', 'remember', 'edit')}
MESSAGING = {f'cairn_{name}' for name in ('agents', 'send', 'inbox', 'ack', 'complete', 'renew', 'event_status')}


def check_relative_operations(fixture, query):
    """Exercise real V2 file tools and distinct sessions on one installed plugin instance."""
    work = fixture.work
    sub = work / 'sub'
    sub.mkdir()
    for name in ('edit', 'grep', 'glob', 'failed', 'isolated'):
        (sub / (name + '.go')).write_text('package fixture\nvar ' + name + ' = 1\n')
    (work.parent / 'outside.go').write_text('package outside\n')

    def search(key):
        return key, 'cairn_search', {'query': query}

    edited = 'package fixture\nvar edit = 2\n'
    written = 'package fixture\nvar written = 1\n'
    first, second, resumed = fixture.run_sessions([
        {'calls': [
            ('edit', 'edit', {'path': 'sub/edit.go', 'oldString': 'var edit = 1', 'newString': 'var edit = 2'}),
            ('write', 'write', {'path': 'sub/written.go', 'content': written}),
            ('grep', 'grep', {'path': 'sub', 'pattern': 'var grep = 1'}),
            ('glob', 'glob', {'path': 'sub', 'pattern': 'glob.go'}),
            search('observed'),
        ]},
        {'calls': [search('fresh'), ('read', 'read', {'path': 'sub/isolated.go'}), search('own')]},
        {'resume': 0, 'calls': [search('retained')]},
    ])
    assert first['session'] != second['session'] and first['session'] == resumed['session']
    for key in ('edit', 'write', 'grep', 'glob'):
        assert first['results'][key]['status'] == 'completed', first['results'][key]
    assert (sub / 'edit.go').read_text() == edited
    assert (sub / 'written.go').read_text() == written

    def refs(*names):
        return [{'kind': 'file', 'name': 'sub/' + name + '.go'} for name in names]

    expected = refs('edit', 'written', 'grep', 'glob')
    observations = {}
    for turn, key, entities in ((first, 'observed', expected),
                                (second, 'fresh', []), (second, 'own', refs('isolated')),
                                (resumed, 'retained', expected)):
        actual = json.loads(turn['results'][key]['output'])['query_entities']
        assert actual == entities, (key, actual, entities)
        observations[key] = actual
    negative = fixture.run([
        ('directory', 'read', {'path': 'sub'}),
        ('outside-read', 'read', {'path': '../outside.go'}),
        ('empty-grep', 'grep', {'path': 'sub/failed.go', 'pattern': 'NO_FIXTURE_MATCH'}),
        ('failed-edit', 'edit', {'path': 'sub/failed.go', 'oldString': 'NO_FIXTURE_MATCH', 'newString': 'unused'}),
        search('filtered'),
    ])
    for key in ('directory', 'outside-read', 'empty-grep'):
        assert negative['results'][key]['status'] == 'completed', negative['results'][key]
    assert negative['results']['failed-edit']['status'] == 'error', negative['results']['failed-edit']
    filtered = json.loads(negative['results']['filtered']['output'])['query_entities']
    assert filtered == [], filtered
    observations['filtered'] = filtered
    (work / 'result.json').write_text(json.dumps([first, second, resumed, negative], indent=2) + '\n')
    evidence = {'sessions': [turn['session'] for turn in (first, second, resumed)], 'observations': observations}
    return first['declared'], sum(turn['requests'] for turn in (first, second, resumed, negative)), evidence


def check(binary, root, environment, opencode, *, token_file=None):
    output = root / 'recent-file-session'
    output.mkdir(mode=0o700)
    token_file = token_file or root / 'hosted-agent.token'
    client = [binary, 'agent', '--socket', str(root / 'api.sock'),
              '--token-file', str(token_file)]
    marker = 'recentfiles' + uuid.uuid4().hex
    name = marker + '.go'
    refs = [dict(kind='file', name=name)]
    result = subprocess.run([*client, 'remember', '--repo', 'fixture:socket', '--shareable',
                             '--entity-file', name, 'Check every known applicability mismatch first.'],
                            env=environment, capture_output=True, text=True, check=True, timeout=15)
    saved = json.loads(result.stdout)['data']
    binary = str(Path(binary).resolve())
    mounts = [] if Path(binary).is_relative_to(root) else [(binary, binary, 'ro')]
    reports = []
    for case in ('relative-operations', 'baseline', 'enabled', 'search-denied', 'scope-denied', 'read-denied',
                 'config-messaging'):
        work = output / case
        work.mkdir()
        subprocess.run(['git', 'init', '-q', str(work)], check=True, timeout=10)
        (work / name).write_text('package fixture\n')
        (work / 'second.go').write_text('package fixture\n')
        user_config = case == 'config-messaging'
        recent_files = case != 'baseline'
        target = work / ('config/opencode' if user_config else '.opencode')
        destination = ['--project', str(work)]
        if user_config:
            target.mkdir(parents=True)
            destination = ['--config-dir', str(target), '--messaging']
        if recent_files:
            destination.append('--recent-files')
        command = sandbox_command(root, work.relative_to(root), mounts, {'PATH': '/usr/bin:/bin'},
                                  [binary, 'opencode-install', *destination, '--socket', str(root / 'api.sock'),
                                   '--token-file', str(token_file), '--repo', 'fixture:socket'], include_home_go=False)
        command.insert(1, '--unshare-net')
        installed = subprocess.run(command, capture_output=True, text=True, check=True, timeout=15)
        files = json.loads(installed.stdout)['data']['files']
        expected = {'cairn.json', 'tools/cairn.ts', 'plugins/cairn-native-v2.ts'}
        if recent_files:
            expected.update({'tools/cairn-recent-files.ts', 'plugins/cairn-recent-files.ts'})
        manifest = {str(Path(file['path']).relative_to(target)): file['sha256'] for file in files}
        assert set(manifest) == expected and all(file['state'] == 'written' for file in files), files
        timestamps = {}
        for relative, digest in manifest.items():
            path = target / relative
            info = path.stat()
            assert stat.S_IMODE(info.st_mode) == 0o600, relative
            assert hashlib.sha256(path.read_bytes()).hexdigest() == digest, relative
            timestamps[relative] = (info.st_ino, info.st_mtime_ns)
        repeated = subprocess.run(command, capture_output=True, text=True, check=True, timeout=15)
        unchanged = json.loads(repeated.stdout)['data']['files']
        assert unchanged == [dict(file, state='unchanged') for file in files], unchanged
        for relative, timestamp in timestamps.items():
            info = (target / relative).stat()
            assert (info.st_ino, info.st_mtime_ns) == timestamp, relative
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
        if user_config:
            calls.append(('agents', 'cairn_agents', {'project': 'no-fixture-sessions-in-this-project'}))
        permissions = {'*': 'deny', **{tool: 'allow' for tool in sorted(MEMORY | MESSAGING)},
                       'read': 'deny' if case == 'read-denied' else 'allow',
                       'cairn_search': 'deny' if case == 'search-denied' else 'allow'}
        if case == 'scope-denied':
            permissions['cairn_search'] = {'*': 'allow', 'fixture:socket': 'deny'}
        if case == 'relative-operations':
            permissions.update(dict.fromkeys(('edit', 'write', 'grep', 'glob', 'external_directory'), 'allow'))
        fixture = NativeOpenCode(opencode, root, work, permissions, binds=mounts, user_config=user_config)
        denied = [tool for tool in ('read', 'cairn_search') if permissions[tool] == 'deny']
        evidence = {}
        if case == 'relative-operations':
            declared, request_count, evidence = check_relative_operations(fixture, query)
        else:
            report = fixture.run(calls, unadvertised=denied)
            (work / 'result.json').write_text(json.dumps(report, indent=2) + '\n')
            declared, request_count = report['declared'], report['requests']
            assert request_count == len(calls) + 1, (case, request_count)
        advertised = {tool for tool in declared if tool.startswith('cairn_')}
        expected_tools = MEMORY | MESSAGING if user_config else MEMORY
        assert advertised == expected_tools - set(denied), (case, advertised)
        for relative, digest in manifest.items():
            assert hashlib.sha256((target / relative).read_bytes()).hexdigest() == digest, relative
        reports.append(dict(case=case, main_requests=request_count, inference_calls=0, passed=True,
                            rerun_unchanged=True, installed_files=manifest, advertised_tools=sorted(advertised),
                            **evidence))
        if case == 'relative-operations':
            continue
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
            has_hints = case in ('enabled', 'config-messaging')
            assert first['query_entities'] == (refs if has_hints else []), (case, first)
            assert [e['record_id'] for e in first['index']] == ([saved['record_id']] if has_hints else []), (case, first)
        if user_config:
            assert json.loads(results['agents']['output']) == {'agents': [], 'more': False}, results['agents']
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
    report = dict(schema='cairn.recent-file-session-check/1',
                  opencode_sha256=hashlib.sha256(Path(opencode).read_bytes()).hexdigest(), cases=reports)
    (output / 'report.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report))
    return report


if __name__ == '__main__':
    from disposable_host import DisposableHost, OwnedCluster

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--opencode', default='opencode')
    parser.add_argument('--cairn', type=lambda value: Path(value).resolve())
    parser.add_argument('--report', type=Path, required=True)
    args = parser.parse_args()
    binary = args.cairn or built_cairn()
    opencode = native_opencode(args.opencode)
    with tempfile.TemporaryDirectory(prefix='cairn-v2-', dir=Path.home() / '.cache') as temporary:
        root = Path(temporary)
        with OwnedCluster.start(root / 'pg') as cluster:
            with DisposableHost.start(cluster, repo='fixture:socket', binary=binary, home=root / 'api',
                                      roles=('worker',)) as host:
                result = check(str(binary), host.home, host.env, opencode, token_file=host.token('worker'))
    args.report.write_text(json.dumps(result, indent=2) + '\n')
