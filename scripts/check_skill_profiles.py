"""Check shipped skills and client routes against the tools a facade actually serves.

For every shipped client route this renders the real generator output, parses
the launch argv, starts the stdio facade, reads tools/list and derives the
effective tool set from the client's own allowlist or permission policy. Skill
and guide references are checked by file and line against those sets. The
facade answers tools/list without contacting the API, so the check needs no
database, credentials or network and runs standalone or from check_mcp.

Standalone: python3 -B scripts/check_skill_profiles.py BINARY
"""
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import select
import subprocess
import sys
import tempfile
import tomllib

REPO = Path(__file__).resolve().parent.parent

# Written out independently of the Go registration code.
MEMORY = ('cairn_search', 'cairn_pull', 'cairn_pull_evidence', 'cairn_remember', 'cairn_prepare_note',
          'cairn_edit', 'cairn_history', 'cairn_assessments', 'cairn_assess', 'cairn_client_info')
MESSAGING = ('cairn_agents', 'cairn_send', 'cairn_inbox', 'cairn_ack', 'cairn_complete',
             'cairn_renew', 'cairn_event_status', 'cairn_campaign')
DOCUMENTARIAN = ('cairn_dispatch_status', 'cairn_documentarian_status', 'cairn_documentarian_propose',
                 'cairn_documentarian_claim', 'cairn_documentarian_apply')
MODES = {
    'memory': (frozenset(MEMORY), []),
    'messaging': (frozenset(MEMORY + MESSAGING), ['--messaging']),
    'documentarian': (frozenset(MEMORY + MESSAGING + DOCUMENTARIAN), ['--messaging', '--documentarian']),
}
PROFILES = (None, 'compact/1', 'full')

# Each shipped skill or client guide declares the facade mode it needs and the
# mode whose tools it may use when present. A new skill file that names tools
# must be classified here before the check passes.
DOCUMENTS = {
    'skills/cairn/SKILL.md': ('memory', 'messaging', ('codex', 'claude', 'opencode', 'muse')),
    'skills/cairn/references/handoffs.md': ('memory', 'memory', ('codex', 'claude', 'opencode', 'muse')),
    'skills/cairn/references/events.md': ('messaging', 'messaging', ('codex', 'claude', 'opencode', 'muse')),
    'skills/cairn/references/operator.md': ('messaging', 'messaging', ('codex', 'claude', 'opencode', 'muse')),
    'skills/cairn-coordinator/SKILL.md': ('messaging', 'messaging', ('codex', 'claude', 'opencode', 'muse')),
    'integrations/muse/skills/cairn/SKILL.md': ('memory', 'messaging', ('muse',)),
    'integrations/muse/skills/cairn/references/events.md': ('messaging', 'messaging', ('muse',)),
    'integrations/muse/README.md': ('memory', 'messaging', ('muse',)),
    'plugins/cairn-windows/README.md': ('memory', 'memory', ('windows-claude',)),
    'plugins/cairn-codex-windows/README.md': ('memory', 'memory', ('windows-codex',)),
    'plugins/cairn-antigravity-windows/README.md': ('memory', 'memory', ('windows-antigravity',)),
}

# The Windows renderer keeps the guarded shared skill body and its references.
# Its remote facade offers memory, with guarded messaging sections in the text.
SHARED_SKILL_DOCUMENTS = {
    document: optional for document, (_, optional, _) in DOCUMENTS.items()
    if document.startswith('skills/cairn/')
}
for directory, client in (('cairn-windows', 'windows-claude'),
                          ('cairn-codex-windows', 'windows-codex'),
                          ('cairn-antigravity-windows', 'windows-antigravity')):
    for document, optional in SHARED_SKILL_DOCUMENTS.items():
        DOCUMENTS[f'plugins/{directory}/{document}'] = ('memory', optional, (client,))

# A tool name, not a shell variable such as $cairn_run or cairn_run=$(...).
REFERENCE = re.compile(r'(?<![$\w])(cairn_[a-z_]+)\b(?!\s*=)')


class ParityError(AssertionError):
    pass


def difference(expected, actual):
    """Return missing, extra and duplicate counts by name, so equal counts still differ."""
    actual_list = list(actual)
    actual_set = set(actual_list)
    return sorted(set(expected) - actual_set), sorted(actual_set - set(expected)), len(actual_list) - len(actual_set)


def compare(label, expected, actual):
    missing, extra, duplicates = difference(expected, actual)
    if missing or extra or duplicates:
        raise ParityError(f'{label}: missing {missing}, extra {extra}, duplicates {duplicates}')


def check_route_tools(label, route, mode, expected, actual, found):
    """Exact name check for one route and mode.

    A failure lists missing, extra and duplicate names and every shipped skill
    or guide line on this route that names a missing tool. The check stays
    exact when no shipped line names the tool.
    """
    missing, extra, duplicates = difference(expected, actual)
    if not (missing or extra or duplicates):
        return
    affected = []
    for path, line, tool in found:
        required, _, routes = DOCUMENTS[path]
        if tool in missing and route in routes:
            need = 'requires' if tool in MODES[required][0] else 'may use'
            affected.append(f'{path}:{line} {need} {tool}')
    lines = '; '.join(affected) if affected else 'no shipped skill line names a missing tool'
    raise ParityError(f'{label} (route {route}, mode {mode}): missing {missing}, extra {extra}, '
                      f'duplicates {duplicates}; affected skill lines: {lines}')


def references(root=REPO, documents=DOCUMENTS):
    """Return (path, line, tool) for each tool reference in a shipped document."""
    found = []
    shipped = sorted({*root.glob('skills/*/SKILL.md'), *root.glob('skills/*/references/*.md'),
                      *root.glob('plugins/*/skills/*/SKILL.md'), *root.glob('plugins/*/skills/*/references/*.md'),
                      *root.glob('plugins/*/README.md'),
                      *root.glob('integrations/*/skills/*/SKILL.md'), *root.glob('integrations/*/skills/*/references/*.md'),
                      *root.glob('integrations/muse/README.md')})
    for path in shipped:
        relative = path.relative_to(root).as_posix()
        for number, line in enumerate(path.read_text().splitlines(), 1):
            for match in REFERENCE.finditer(line):
                if relative not in documents:
                    raise ParityError(f'{relative}:{number} names {match.group(1)} but the document has no declared profile')
                found.append((relative, number, match.group(1)))
    return found


def check_references(found, documents=DOCUMENTS):
    known = set(MODES['documentarian'][0])
    for path, line, tool in found:
        required, optional, _ = documents[path]
        if tool not in known:
            raise ParityError(f'{path}:{line} names {tool}, which no facade mode serves')
        if tool not in MODES[required][0] | MODES[optional][0]:
            raise ParityError(f'{path}:{line} names {tool}, outside its declared {required}/{optional} profile')


def environment(base):
    env = {key: value for key, value in base.items() if key not in ('CLAUDE_CODE_SESSION_ID', 'MUSE_SESSION_ID')}
    env['CAIRN_DATABASE_URL'] = 'host=/absent-skill-profile-db dbname=denied'
    return env


@contextmanager
def facade(command, env):
    process = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, text=True, env=env)
    number = 0

    def request(method, params):
        nonlocal number
        number += 1
        process.stdin.write(json.dumps(dict(jsonrpc='2.0', id=number, method=method, params=params)) + '\n')
        process.stdin.flush()
        if not select.select([process.stdout], [], [], 15)[0]:
            raise ParityError(f'MCP response timed out: {command}')
        line = process.stdout.readline()
        if not line:
            raise ParityError(f'MCP exited without a response: {process.stderr.read()}')
        response = json.loads(line)
        if response.get('id') != number or 'error' in response:
            raise ParityError(f'MCP {method} failed: {response}')
        return response['result'], line

    try:
        request('initialize', dict(protocolVersion='2025-06-18', capabilities={},
                                   clientInfo=dict(name='cairn-skill-profile-check', version='1')))
        process.stdin.write(json.dumps(dict(jsonrpc='2.0', method='notifications/initialized', params={})) + '\n')
        process.stdin.flush()
        yield request('tools/list', {})
    finally:
        process.stdin.close()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)
        stderr = process.stderr.read()
        process.stdout.close()
        process.stderr.close()
    if process.returncode != 0:
        raise ParityError(f'MCP exited {process.returncode}: {stderr}')


def strip_descriptions(value):
    if isinstance(value, dict):
        return {key: strip_descriptions(item) for key, item in value.items() if key != 'description'}
    if isinstance(value, list):
        return [strip_descriptions(item) for item in value]
    return value


def check_argv(label, argv, flags, profile):
    """The launch argv must be a well-formed `cairn mcp` invocation for the mode."""
    if argv[1] != 'mcp':
        raise ParityError(f'{label}: argv does not start the facade: {argv}')
    for flag in ('--socket', '--token-file', '--repo', '--task', '--run'):
        if argv.count(flag) != 1 or argv.index(flag) + 1 >= len(argv) or argv[argv.index(flag) + 1].startswith('--'):
            raise ParityError(f'{label}: {flag} is missing or has no value: {argv}')
    for flag in ('--messaging', '--documentarian'):
        if (flag in argv) != (flag in flags):
            raise ParityError(f'{label}: {flag} presence differs from the requested mode: {argv}')
    want_profile = profile or 'compact/2'
    if argv[argv.index('--tool-profile') + 1] != want_profile:
        raise ParityError(f'{label}: --tool-profile is not {want_profile}: {argv}')


def render(binary, generator, args, env, cwd):
    result = subprocess.run([binary, generator, *args], capture_output=True, text=True,
                            env=env, cwd=cwd, timeout=10)
    return result


def route_config(generator, stdout):
    """Return (argv, policy) from a generator's output.

    The policy is Codex's enabled_tools list, OpenCode's raw permission map, or
    None when the client adds no restriction (Claude Code, default OpenCode).
    """
    if generator == 'codex-config':
        server = tomllib.loads(stdout)['mcp_servers']['cairn']
        return [server['command'], *server['args']], server['enabled_tools']
    config = json.loads(stdout)
    if generator == 'claude-config':
        server = config['mcpServers']['cairn']
        if server['type'] != 'stdio' or set(config) != {'mcpServers'}:
            raise ParityError(f'claude-config emitted an unexpected entry: {config}')
        return [server['command'], *server['args']], None
    if set(config) - {'mcp', 'permission'}:
        raise ParityError(f'opencode-config emitted unexpected keys: {config}')
    command = config['mcp']['cairn']['command']
    permission = config.get('permission')
    if permission is not None and not isinstance(permission, dict):
        raise ParityError(f'opencode-config permission is not a map: {permission!r}')
    return command, permission


# OpenCode names an MCP tool <server>_<tool>; the generated server is "cairn".
OPENCODE_SERVER = 'cairn'


def check_opencode_permission(label, permission, served_names, allowed):
    """Require the exact generated policy: deny by default, allow only `allowed`.

    Every key must be "*" or an alias of a served tool, and every value must
    match. Extra entries are refused whatever their value, so an added "ask"
    or a "deny" for a misspelled alias fails as well as a widened grant.
    """
    expected = {'*': 'deny', **{f'{OPENCODE_SERVER}_{tool}': 'allow' for tool in allowed}}
    problems = []
    if permission is None:
        problems.append('no permission policy')
        permission = {}
    for key, value in permission.items():
        tool = key.removeprefix(OPENCODE_SERVER + '_') if key.startswith(OPENCODE_SERVER + '_') else None
        if key != '*' and tool not in served_names:
            problems.append(f'{key!r} is not an alias of a served tool')
        elif key not in expected:
            problems.append(f'{key!r}: {value!r} is an extra policy entry')
        elif value != expected[key]:
            problems.append(f'{key!r} is {value!r}, not {expected[key]!r}')
    problems += [f'{key!r} is missing' for key in sorted(expected.keys() - permission.keys())]
    if problems:
        raise ParityError(f'{label} permission differs from {expected}: ' + '; '.join(problems))


def served(label, argv, env, expected, allowlist=None, route=None, mode=None, found=()):
    with facade(argv, env) as (result, wire):
        names = [tool['name'] for tool in result['tools']]
        check_route_tools(label + ' tools/list', route, mode, expected, names, found)
        if allowlist is not None:
            check_route_tools(label + ' allowlist', route, mode, expected, allowlist, found)
        schemas = {tool['name']: strip_descriptions(tool['inputSchema']) for tool in result['tools']}
        model_bytes = sum(len(tool['name']) + len(tool.get('description', '')) +
                          len(json.dumps(tool['inputSchema'], separators=(',', ':'))) for tool in result['tools'])
        return names, schemas, len(wire.encode()), model_bytes


def check(binary, root, base_environment):
    binary = str(Path(binary).resolve())
    root = Path(root)
    env = environment(base_environment)
    token_file = root / 'hosted-agent.token'
    secret = token_file.read_text().strip()
    outputs = []
    base = ['--socket', str(root / 'api.sock'), '--token-file', str(token_file), '--repo', 'fixture:skill-profiles',
            '--task', 'skill-profiles', '--run', 'stdio', '--coordination-state-root', str(root / 'state')]
    found = references()
    check_references(found)
    effective = {}
    measurements = []
    for generator in ('codex-config', 'claude-config', 'opencode-config'):
        client = generator.removesuffix('-config')
        for mode, (expected, flags) in MODES.items():
            reference_schemas = None
            for profile in PROFILES:
                label = f'{client}/{mode}/{profile or "default"}'
                args = [*(base if flags else base[:-2]), *flags, *(['--tool-profile', profile] if profile else [])]
                result = render(binary, generator, args, env, root)
                outputs.append(result.stdout + result.stderr)
                if result.returncode != 0 or result.stderr:
                    raise ParityError(f'{label}: generator failed: {result.stderr}')
                argv, allowlist = route_config(generator, result.stdout)
                if generator == 'opencode-config' and allowlist is not None:
                    raise ParityError(f'{label}: opencode-config added a permission policy without --memory-only: {allowlist}')
                check_argv(label, argv, flags, profile)
                names, schemas, wire, model = served(label, argv, env, expected, allowlist, client, mode, found)
                effective.setdefault(client, {})[mode] = set(allowlist if allowlist is not None else names)
                if reference_schemas is None:
                    reference_schemas = schemas
                elif schemas != reference_schemas:
                    changed = sorted(name for name in schemas if schemas[name] != reference_schemas.get(name))
                    raise ParityError(f'{label}: validation schemas differ across tool profiles: {changed}')
                if client == 'codex':
                    measurements.append((mode, profile or 'compact/2', len(names), wire, model))
    # OpenCode memory-only is an explicitly narrower policy: search and pull.
    result = render(binary, 'opencode-config', [*base[:-2], '--memory-only'], env, root)
    outputs.append(result.stdout + result.stderr)
    argv, permission = route_config('opencode-config', result.stdout)
    names, _, _, _ = served('opencode/memory-only', argv, env, MODES['memory'][0], route='opencode', mode='memory', found=found)
    check_opencode_permission('opencode/memory-only', permission, names, ('cairn_search', 'cairn_pull'))
    # Muse launches the facade itself; messaging is on unless CAIRN_MESSAGING=0.
    muse_env = dict(env, CAIRN_BIN=binary, CAIRN_SOCKET=str(root / 'api.sock'), CAIRN_TOKEN_FILE=str(token_file),
                    CAIRN_REPO='fixture:skill-profiles', CAIRN_REGISTER='0', CAIRN_HOME=str(root),
                    MUSE_SESSION_ID='0f3c2b1a-5d4e-4f60-8a7b-9c0d1e2f3a4b')
    for mode, messaging in (('messaging', '1'), ('memory', '0')):
        names, _, _, _ = served(f'muse/{mode}', ['sh', str(REPO / 'integrations/muse/mcp/launch.sh')],
                                dict(muse_env, CAIRN_MESSAGING=messaging), MODES[mode][0],
                                route='muse', mode=mode, found=found)
        effective.setdefault('muse', {})[mode] = set(names)
    # Every advertised native route must serve each tool its skills require
    # when started in the mode the skill names.
    for path, line, tool in found:
        required, optional, routes = DOCUMENTS[path]
        for route in routes:
            if route.startswith('windows-'):
                continue  # Static remote contract, checked below.
            if tool in MODES[required][0] and tool not in effective[route][required]:
                raise ParityError(f'{path}:{line} requires {tool}, which {route} in {required} mode does not enable')
            if tool not in effective[route][optional]:
                raise ParityError(f'{path}:{line} names {tool}, which {route} in {optional} mode does not enable')
    check_windows_plugins()
    check_negative_cases(binary, root, env, base, outputs, found)
    for output in outputs:
        if secret and secret in output:
            raise ParityError('a generator printed the token file contents')
    for mode, profile, count, wire, model in measurements:
        print(f'  codex {mode} {profile}: {count} tools, tools/list wire {wire} bytes, model-facing ~{model} bytes')
    print(f'Skill/profile parity: {len(found)} skill and guide references across {len({p for p, _, _ in found})} documents; '
          'Codex, Claude Code and OpenCode generators in memory, messaging and documentarian modes under default, '
          'compact/1 and full profiles; OpenCode memory-only exact permission map; Muse launcher with and without messaging. '
          'The native opencode-install adapter is not an MCP route and is not checked here (see test_opencode_tool_parity.py). '
          'Windows plugins are static ssh contracts (not launched); Agy and Hermes use the direct argv.')


def check_windows_plugins():
    """The Windows plugins are static ssh forced-command contracts, not native launches."""
    for manifest, servers in (('plugins/cairn-windows/.claude-plugin/plugin.json', 'mcpServers'),
                              ('plugins/cairn-codex-windows/.mcp.json', 'mcpServers'),
                              ('plugins/cairn-antigravity-windows/mcp_config.json', 'mcpServers')):
        server = json.loads((REPO / manifest).read_text())[servers]['cairn']
        if server['command'] != 'ssh.exe' or server['args'][-2:] != ['cairn-mcp', 'false']:
            raise ParityError(f'{manifest}: no longer the static ssh forced-command contract: {server}')
    agy_manifest = json.loads((REPO / 'plugins/cairn-antigravity-windows/plugin.json').read_text())
    if agy_manifest.get('name') != 'cairn-windows':
        raise ParityError(f'plugins/cairn-antigravity-windows/plugin.json: unexpected plugin name: {agy_manifest}')


def check_negative_cases(binary, root, env, base, outputs, found):
    def refused(label, generator, args, needle):
        result = render(binary, generator, args, env, root)
        outputs.append(result.stdout + result.stderr)
        if result.returncode == 0 or result.stdout or needle not in result.stderr:
            raise ParityError(f'{label}: not refused before output: rc={result.returncode} {result.stdout!r} {result.stderr!r}')

    def must_fail(label, action):
        try:
            action()
        except ParityError as failure:
            return str(failure)
        raise ParityError(f'negative case passed: {label}')

    expected = MODES['messaging'][0]
    swapped = sorted(expected - {'cairn_campaign'} | {'cairn_campaigns'})
    must_fail('equal-count substitution', lambda: compare('swap', expected, swapped))
    must_fail('extra grant', lambda: compare('grant', expected, [*expected, 'cairn_documentarian_apply']))
    must_fail('duplicate hides a missing tool', lambda: compare('dup', expected, [*sorted(expected)[1:], sorted(expected)[1]]))
    # A parsed generated Codex messaging entry with cairn_campaign swapped at
    # equal count must fail and name the coordinator skill's real lines.
    entry = render(binary, 'codex-config', [*base, '--messaging'], env, root)
    _, generated = route_config('codex-config', entry.stdout)
    swapped_entry = ['cairn_campaigns' if name == 'cairn_campaign' else name for name in generated]
    coordinator = [f'{path}:{line}' for path, line, tool in found
                   if tool == 'cairn_campaign' and path == 'skills/cairn-coordinator/SKILL.md']
    message = must_fail('generated Codex entry with cairn_campaign swapped', lambda: check_route_tools(
        'codex/messaging/default allowlist', 'codex', 'messaging', MODES['messaging'][0], swapped_entry, found))
    if len(swapped_entry) != len(generated) or not coordinator or "missing ['cairn_campaign']" not in message \
            or "extra ['cairn_campaigns']" not in message \
            or not all(f'{line} requires cairn_campaign' in message for line in coordinator):
        raise ParityError(f'campaign swap diagnostic lacks the names or coordinator lines {coordinator}: {message}')
    print('  negative: ' + message)
    # Exactness does not depend on a skill naming the tool.
    unreferenced = sorted(MODES['memory'][0] - {tool for _, _, tool in found})
    if not unreferenced:
        raise ParityError('every memory tool is named by a skill; choose another unreferenced-tool negative')
    renamed = [name + '_renamed' if name == unreferenced[0] else name for name in sorted(MODES['memory'][0])]
    message = must_fail('unreferenced tool swapped', lambda: check_route_tools(
        'codex/memory/default allowlist', 'codex', 'memory', MODES['memory'][0], renamed, found))
    if 'no shipped skill line names a missing tool' not in message or unreferenced[0] not in message:
        raise ParityError(f'unreferenced swap diagnostic is not exact: {message}')
    print('  negative: ' + message)
    # The generated OpenCode memory-only entry must match exactly; each mutation
    # of the parsed entry is re-serialized and read back through route_config.
    generated = json.loads(render(binary, 'opencode-config', [*base[:-2], '--memory-only'], env, root).stdout)
    memory_names = MODES['memory'][0]

    def opencode_policy(change):
        mutated = json.loads(json.dumps(generated))
        change(mutated['permission'])
        _, policy = route_config('opencode-config', json.dumps(mutated))
        check_opencode_permission('mutated opencode/memory-only', policy, memory_names, ('cairn_search', 'cairn_pull'))

    opencode_policy(lambda permission: None)  # The unmodified entry passes.
    for label, change, needle in (
            ('added ask for a served tool', lambda p: p.update({'cairn_cairn_remember': 'ask'}), "'cairn_cairn_remember': 'ask' is an extra"),
            ('added deny for a wrong alias', lambda p: p.update({'cairn_cairn_wrong': 'deny'}), "'cairn_cairn_wrong' is not an alias"),
            ('alias without the server prefix', lambda p: p.update({'cairn_search': p.pop('cairn_cairn_search')}),
             "'cairn_search' is not an alias"),
            ('widened default', lambda p: p.update({'*': 'allow'}), "'*' is 'allow', not 'deny'"),
            ('allow changed to ask', lambda p: p.update({'cairn_cairn_pull': 'ask'}), "'cairn_cairn_pull' is 'ask', not 'allow'"),
            ('grant removed', lambda p: p.pop('cairn_cairn_pull'), "'cairn_cairn_pull' is missing"),
            ('extra allow', lambda p: p.update({'cairn_cairn_edit': 'allow'}), "'cairn_cairn_edit': 'allow' is an extra")):
        message = must_fail(f'opencode memory-only {label}', lambda change=change: opencode_policy(change))
        if needle not in message:
            raise ParityError(f'opencode memory-only {label}: diagnostic lacks {needle!r}: {message}')
    print(f'  negative: {message}')
    rendered = render(binary, 'codex-config', [*base, '--messaging', '--documentarian'], env, root)
    argv, allowlist = route_config('codex-config', rendered.stdout)
    dropped = [arg for arg in argv if arg != '--documentarian']
    must_fail('dropped --documentarian', lambda: served('dropped', dropped, env, MODES['documentarian'][0], allowlist, 'codex', 'documentarian', found))
    must_fail('argv without the dropped flag', lambda: check_argv('dropped', dropped, ['--messaging', '--documentarian'], None))
    must_fail('unknown skill tool', lambda: check_references([('skills/cairn/SKILL.md', 1, 'cairn_bogus')]))
    must_fail('skill tool outside its profile',
              lambda: check_references([('plugins/cairn-windows/skills/cairn/SKILL.md', 1, 'cairn_dispatch_status')]))
    with tempfile.TemporaryDirectory(prefix='cairn-skill-profile-') as scratch:
        skill = Path(scratch) / 'skills/new/SKILL.md'
        skill.parent.mkdir(parents=True)
        skill.write_text('Use `cairn_search`.\n')
        must_fail('unclassified skill', lambda: references(Path(scratch)))
    for generator in ('codex-config', 'claude-config', 'opencode-config'):
        refused(f'{generator} documentarian without messaging', generator, [*base[:-2], '--documentarian'],
                '--documentarian requires --messaging')
        refused(f'{generator} unknown tool profile', generator, [*base[:-2], '--tool-profile', 'compact/3'], 'tool profile')
        refused(f'{generator} missing repo', generator, ['--socket', '/s', '--token-file', '/t', '--task', 't', '--run', 'r'],
                'repository')
    for extra in (['--messaging'], ['--messaging', '--documentarian']):
        refused(f'opencode memory-only with {extra}', 'opencode-config', [*base, *extra, '--memory-only'], 'omit --memory-only')


def main(binary):
    with tempfile.TemporaryDirectory(prefix='cairn-skill-profiles-') as directory:
        root = Path(directory)
        token = root / 'hosted-agent.token'
        token.write_text('not-a-credential-' + os.urandom(8).hex() + '\n')
        token.chmod(0o600)
        check(binary, root, dict(os.environ, HOME=directory))


if __name__ == '__main__':
    main(sys.argv[1])
