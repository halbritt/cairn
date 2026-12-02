#!/usr/bin/env python3
"""Stage hook settings; publish-agy explicitly selects checked Go publication."""
import argparse
import copy
import importlib.util
import json
from pathlib import Path
import shlex
import signal
import sys
import tempfile

# This is the explicitly selected installer package, not a runtime payload
# discovered next to a receipt. Its companion tool is an external trust anchor.
spec = importlib.util.spec_from_file_location('selected_install_tool', Path(__file__).with_name('stage_lifecycle_compatibility.py'))
installation = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installation)

MEMORY = {
    'codex': {'SessionStart': 13, 'UserPromptSubmit': 13, 'PreCompact': 150, 'Stop': 150},
    'claude': {'SessionStart': 13, 'UserPromptSubmit': 13, 'PreCompact': 150, 'SessionEnd': 150,
               'PostToolUse': 13, 'PostToolUseFailure': 13},
    'opencode': {'SessionStart': 13, 'UserPromptSubmit': 13, 'PreCompact': 150, 'SessionEnd': 150,
                 'PostToolUse': 13, 'PostToolUseFailure': 13},
    'hermes': {'SessionStart': 13, 'UserPromptSubmit': 13, 'PreCompact': 150, 'SessionEnd': 150,
               'PostToolUse': 13, 'PostToolUseFailure': 13},
    'agy': {},
}
COORDINATION = {
    harness: {event: 2 if event in ('SessionEnd', 'Interrupt', 'PostToolUse') else 15 for event in events}
    for harness, events in {
        'codex': ('SessionStart', 'UserPromptSubmit', 'Stop', 'SessionEnd', 'Interrupt', 'PostToolUse'),
        'claude': ('SessionStart', 'UserPromptSubmit', 'Stop', 'SessionEnd', 'PostToolUse'),
        'opencode': ('TurnStart', 'TurnEnd', 'SessionEnd', 'PostToolUse', 'ToolStart', 'ToolEnd'),
        'hermes': ('TurnStart', 'TurnEnd', 'ProviderObservation', 'SessionEnd'),
        'agy': ('PreInvocation', 'Stop'),
    }.items()
}


def selected_data(pin, limit=1024 * 1024):
    return json.loads(installation.read_selected(pin, limit).decode('utf-8'))


def checked_go_launcher(stager, image, role, vector):
    flags = ['--receipt', '--receipt-sha256', '--role', '--entrypoint',
             '--config', '--hook-timeout', '--launch-root', '--shell']
    if len(vector) == 21 and vector[5::2] == flags:
        selected = vector[5:]  # retained /1 vector: interpreter, isolation, literal
    elif len(vector) == 18 and vector[2::2] == flags and vector[0] == image:
        selected = vector[2:]  # Go-only /2 vector: image, role
    else:
        raise ValueError('unsupported checked Go launch vector')
    launch_root, shell = vector[-3], vector[-1]
    raw = ('#!' + shell + '\nexec ' + shlex.join([image, role, *selected]) + ' -- "$@"\n').encode('utf-8')
    identity = installation.sha(raw)
    with tempfile.TemporaryDirectory(prefix='cairn-hook-launcher-') as temporary:
        source = Path(temporary) / 'inbox'
        source.write_bytes(raw)
        source.chmod(0o600)
        member = dict(name='inbox', path=str(source), sha256=identity, executable=True)
        selected = installation.backend(stager, ['directory', '--root', launch_root],
                                        dict(identity=identity, files=[member]))
    launcher = str(Path(selected['path']) / 'inbox')
    member['path'] = launcher
    installation.backend(stager, ['inspect-directory', '--root', launch_root],
                         dict(identity=identity, files=[member]))
    return [launcher]


def retained_definitions(stager, plan):
    install = installation.inspect_retained(stager, plan['selection'], plan['coordination_index'])
    index = plan['coordination_index']
    if index >= len(install['coordination_configs']):
        raise ValueError('selected coordination configuration is absent')
    profiles = {'memory': install['memory_config'], 'coordination': install['coordination_configs'][index]}
    all_unbound = not any(selected_data(pin).get('inbox_recall_binding')
                          for pin in [install['memory_config'], *install['coordination_configs']]
                          if not installation.memory_absent(pin))
    if installation.memory_absent(install['memory_config']) and plan['replace_commands']['memory']:
        raise ValueError('coordination-only selection cannot replace memory hooks')
    if plan['harness'] == 'agy' and not all_unbound:
        raise ValueError('Agy coordination requires unbound profiles; bound recall is unsupported')
    rows = []
    for role, profile in profiles.items():
        if role == 'memory' and installation.memory_absent(profile):
            continue
        config = selected_data(profile)
        if config['harness'] != plan['harness'] or config.get('config_home') and config['config_home'] != plan['account_home']:
            raise ValueError('hook harness/account differs from retained configuration')
        launcher = install['launchers'][role]
        if launcher[-1] != profile['path']:
            raise ValueError('retained argv selects another coordination configuration')
        events = dict(MEMORY[plan['harness']] if role == 'memory' else COORDINATION[plan['harness']])
        if role == 'memory' and all_unbound and plan['harness'] == 'opencode' and config.get('recall_mode') == 'agent_tools':
            events['PreToolUse'] = 13
        for event, timeout in events.items():
            argv = [*launcher, *(['--event', event] if plan['harness'] == 'agy' else [])]
            hook = dict(type='command', command=shlex.join(argv), timeout=timeout)
            if role == 'memory' and plan['harness'] == 'codex':
                if event in ('SessionStart', 'UserPromptSubmit'): hook['additionalContextLimit'] = 12000
                if event == 'Stop': hook['async'] = True
            rows.append(dict(role=role, event=event, argv=argv, checked_launcher=launcher, retained_launcher=launcher,
                             hook=hook, implementation='python', reason='verified retained Python/2 hook'))
    return rows, profiles, install['retained_python']


def hook_materials(stager, plan):
    required = {'id', 'selection', 'harness', 'account_home', 'settings', 'replace_commands', 'coordination_index'}
    if plan.get('harness') == 'opencode':
        required |= {'coordination_settings', 'plugins'}
    if (set(plan) not in (required, required | {'legacy'}) or type(plan.get('legacy', False)) is not bool
            or plan['harness'] not in MEMORY or not installation.canonical(plan['account_home'])):
        raise ValueError('explicit supported harness, account home and hook plan required')
    index = plan['coordination_index']
    if type(index) is not int or not 0 <= index < 8:
        raise ValueError('explicit coordination configuration index required')
    if plan.get('legacy', False):
        return retained_definitions(stager, plan)
    install = installation.inspect(stager, plan['selection'])
    generation = installation.backend(stager, ['inspect-generation', '--path', plan['selection']['path'],
                                              '--sha256', plan['selection']['sha256']])
    files = {entry['name']: entry for entry in generation['files']}
    pin = {key: files['selection.json'][key] for key in ('path', 'sha256')}
    metadata = selected_data(pin)
    receipt = selected_data(install['receipt'])
    if index >= len(receipt['coordination_configs']):
        raise ValueError('selected coordination configuration is absent')
    all_unbound = not any(selected_data(pin).get('inbox_recall_binding')
                          for pin in [receipt['memory_config'], *receipt['coordination_configs']]
                          if not installation.memory_absent(pin))
    if installation.memory_absent(receipt['memory_config']) and plan['replace_commands']['memory']:
        raise ValueError('coordination-only selection cannot replace memory hooks')
    if plan['harness'] == 'agy' and not all_unbound:
        raise ValueError('Agy coordination requires unbound profiles; bound recall is unsupported')
    profiles = {'memory': receipt['memory_config'], 'coordination': receipt['coordination_configs'][index]}
    go_only = receipt['schema'] == installation.GO_ONLY_SCHEMA
    rows, go_launchers = [], {}
    for role, profile in profiles.items():
        if role == 'memory' and installation.memory_absent(profile):
            continue
        if role == 'memory' and not MEMORY[plan['harness']]:
            continue
        config = selected_data(profile)
        if config['harness'] != plan['harness']:
            raise ValueError('hook harness differs from selected configuration')
        if config.get('config_home') and config['config_home'] != plan['account_home']:
            raise ValueError('hook account differs from selected configuration')
        ordinary_events = ()
        if role == 'memory' and all_unbound:
            ordinary_events = ('SessionStart', 'UserPromptSubmit')
            if plan['harness'] in ('claude', 'hermes'):
                ordinary_events += ('PostToolUse', 'PostToolUseFailure')
            elif plan['harness'] == 'opencode':
                # Tool observation does not depend on recall_mode; only
                # agent_tools OpenCode installs a PreToolUse callback.
                ordinary_events += ('PostToolUse', 'PostToolUseFailure')
                if config.get('recall_mode') == 'agent_tools':
                    ordinary_events += ('PreToolUse',)
        events = dict(MEMORY[plan['harness']] if role == 'memory' else COORDINATION[plan['harness']])
        if 'PreToolUse' in ordinary_events:
            events['PreToolUse'] = 13
        for event, timeout in events.items():
            label = role + ':' + str(0 if role == 'memory' else index + 1) + ':' + str(timeout)
            retained = [] if go_only else install['launchers'][label]
            launcher = retained
            vector = metadata['anchors'][label]['vector']
            for flag, value in (('--role', role), ('--config', profile['path']), ('--hook-timeout', str(timeout))):
                if vector.count(flag) != 1 or vector[vector.index(flag) + 1:][:1] != [value]:
                    raise ValueError('launcher does not match the selected hook row')
            implementation = 'python'
            reason = ('bound callback' if config.get('inbox_recall_binding') else
                      'ordinary recall for this harness remains Python' if event in ('SessionStart', 'UserPromptSubmit') else
                      'capture or tool observation')
            ordinary_go = event in ordinary_events
            unbound_capture_go = (role == 'memory' and all_unbound
                                  and event in ('PreCompact', 'Stop', 'SessionEnd'))
            bound_go = (role == 'memory' and config.get('inbox_recall_binding') and (
                (plan['harness'] == 'codex' and event in ('SessionStart', 'UserPromptSubmit')
                 or plan['harness'] == 'claude' and event in (
                     'SessionStart', 'UserPromptSubmit', 'PostToolUse', 'PostToolUseFailure'))
                and config.get('recall_mode') == 'agent_tools'
                or plan['harness'] == 'codex' and event in ('PreCompact', 'Stop')
                or plan['harness'] == 'claude' and event in ('PreCompact', 'SessionEnd')))
            if go_only and not (role == 'coordination' or ordinary_go or bound_go or unbound_capture_go):
                raise ValueError('a Go-only generation cannot select the retained Python caller for '
                                 + role + ' ' + event + ' (' + reason + ')')
            if role == 'coordination' or ordinary_go or bound_go or unbound_capture_go:
                if label not in go_launchers:
                    operation = 'memory-capture' if unbound_capture_go else role
                    go_launchers[label] = checked_go_launcher(stager, receipt['binary']['path'], operation, vector)
                launcher = go_launchers[label]
                implementation = 'go'
            if role == 'coordination':
                reason = 'receipt-checked Go coordination hook'
            elif ordinary_go:
                reason = ('receipt-checked ordinary Go recall' if event in ('SessionStart', 'UserPromptSubmit')
                          else 'receipt-checked ordinary Go tool observation')
            elif bound_go:
                kind = ('recall' if event in ('SessionStart', 'UserPromptSubmit') else
                        'tool observation' if event in ('PostToolUse', 'PostToolUseFailure') else 'capture')
                reason = 'receipt-checked bound Go ' + kind
            elif unbound_capture_go:
                reason = 'receipt-checked unbound Go capture'
            elif (not config.get('inbox_recall_binding') and role == 'memory'
                  and plan['harness'] == 'opencode' and event in ('SessionStart', 'UserPromptSubmit')
                  and config.get('recall_mode') != 'agent_tools'):
                reason = 'provider-selected recall'
            argv = [*launcher, 'hook', '--config', profile['path']] if role == 'coordination' else launcher
            if plan['harness'] == 'agy':
                argv += ['--event', event]
            hook = dict(type='command', command=shlex.join(argv), timeout=timeout)
            if role == 'memory' and plan['harness'] == 'codex':
                if event in ('SessionStart', 'UserPromptSubmit'): hook['additionalContextLimit'] = 12000
                if event == 'Stop': hook['async'] = True
            rows.append(dict(role=role, event=event, argv=argv, checked_launcher=launcher, retained_launcher=retained, hook=hook,
                             implementation=implementation, reason=reason))
    return rows, profiles, None


def definitions(stager, plan):
    rows, profiles, _ = hook_materials(stager, plan)
    return rows, profiles


def render_agy(settings, rows, replacements):
    if replacements['memory']:
        raise ValueError('Agy has no ordinary memory hook to replace')
    hooks = settings.setdefault('cairn-coordination', {})
    if type(hooks) is not dict:
        raise ValueError('Agy coordination hooks must be an object')
    for row in rows:
        entries = hooks.setdefault(row['event'], [])
        if type(entries) is not list or any(type(hook) is not dict for hook in entries):
            raise ValueError('Agy event hooks must be a list of objects')
        commands = [*replacements['coordination'], row['hook']['command']]
        matches = [offset for offset, hook in enumerate(entries) if hook.get('command') in commands]
        if len(matches) > 1:
            raise ValueError('ambiguous previous Agy hook definitions')
        if matches:
            entries[matches[0]] = dict(row['hook'])
        else:
            entries.append(dict(row['hook']))
    return settings


def render(plan, rows):
    settings = selected_data(plan['settings'])
    if type(settings) is not dict:
        raise ValueError('hook settings must be an object')
    settings = copy.deepcopy(settings)
    replacements = plan['replace_commands']
    if type(replacements) is not dict or set(replacements) != {'memory', 'coordination'}:
        raise ValueError('explicit previous command lists for both roles required')
    seen = set()
    selected_roles = {command: row['role'] for row in rows
                      for command in (row['hook']['command'], shlex.join(row['checked_launcher']),
                                      shlex.join(row['retained_launcher']))}
    for role, values in replacements.items():
        if type(values) is not list:
            raise ValueError('previous commands must be lists')
        for command in values:
            if type(command) is not str or not command or command in seen:
                raise ValueError('previous commands must be distinct nonempty strings')
            if command in selected_roles and selected_roles[command] != role:
                raise ValueError('previous command selects another current role')
            seen.add(command)
    if plan['harness'] == 'agy':
        return render_agy(settings, rows, replacements)
    hooks = settings.setdefault('hooks', {})
    if type(hooks) is not dict:
        raise ValueError('hook groups must be an object')
    for row in rows:
        groups = hooks.setdefault(row['event'], [])
        if type(groups) is not list:
            raise ValueError('event hook groups must be a list')
        matches = []
        commands = [*replacements[row['role']], row['hook']['command']]
        for group in groups:
            if type(group) is not dict or type(group.get('hooks')) is not list:
                raise ValueError('unsupported hook group shape')
            for offset, hook in enumerate(group['hooks']):
                if type(hook) is not dict:
                    raise ValueError('unsupported hook definition')
                if hook.get('command') in commands:
                    matches.append((group, offset))
        if len(matches) > 1:
            raise ValueError('ambiguous previous hook definitions; select an unambiguous staged input')
        if matches:
            group, offset = matches[0]
            group['hooks'][offset] = dict(row['hook'])
        else:
            groups.append({'hooks': [dict(row['hook'])]})
    return settings


def opencode_payloads(plan, rows):
    """Render the two actual plugin configurations, retaining their old bytes.

    Plugins stay in their installed plugins/ directory. The flat immutable
    generation records that layout; installing it remains a separate action.
    """
    pins = plan['plugins']
    roles = {row['role'] for row in rows}
    if type(pins) is not dict or set(pins) != roles:
        raise ValueError('plugin source pins must match the selected hook roles')
    if plan['replace_commands'] != {'memory': [], 'coordination': []}:
        raise ValueError('OpenCode stages plugin configurations, not shell command replacement lists')
    payloads, layout = {}, {}
    for role, name, key in (('memory', 'lifecycle', 'settings'), ('coordination', 'coordination', 'coordination_settings')):
        if role not in roles:
            continue
        original = installation.read_selected(plan[key], 1024 * 1024)
        config = json.loads(original.decode('utf-8'))
        if type(config) is not dict:
            raise ValueError('plugin configuration must be an object')
        role_rows = [row for row in rows if row['role'] == role]
        if role_rows and all(row['implementation'] == 'go' for row in role_rows):
            config.pop('python', None)
            config.pop('script', None)
        config['commands'] = {row['event']: row['argv'] for row in role_rows}
        configuration = 'cairn-' + name + '.json'
        plugin = 'cairn-' + name + '.ts'
        payloads[configuration] = installation.encoded(config)
        payloads['previous-' + configuration] = original
        payloads[plugin] = installation.read_selected(pins[role], 1024 * 1024)
        layout[configuration] = configuration
        layout[plugin] = 'plugins/' + plugin
    return payloads, layout


def stage(stager, root, plan):
    if not installation.canonical(stager) or not installation.canonical(str(root)):
        raise ValueError('canonical tool and staging root required')
    rows, profiles, retained_python = hook_materials(stager, plan)
    if plan['harness'] == 'opencode':
        payloads, layout = opencode_payloads(plan, rows)
    else:
        settings = render(plan, rows)
        original = installation.read_selected(plan['settings'], 1024 * 1024)
        payloads = {'hook-settings.json': installation.encoded(settings), 'previous-settings.json': original}
        layout = {'hook-settings.json': 'hooks.json' if plan['harness'] in ('codex', 'agy') else 'settings.json'}
    record = dict(schema='cairn.lifecycle-hook-settings/1', harness=plan['harness'], account_home=plan['account_home'],
                  lifecycle_selection=plan['selection'], source_settings=plan['settings'], role_configurations=profiles,
                  rows=rows, layout=layout, plugin_sources=plan.get('plugins', {}),
                  unsupported_operations=['ordinary memory hook'] if plan['harness'] == 'agy' else [],
                  native_trust='not-performed', refresh='not-performed', activation='not-performed')
    if retained_python is not None:
        record['retained_python'] = retained_python
    payloads['hook-selection.json'] = installation.encoded(record)
    with installation.directory(str(root), private=True):
        pass
    with tempfile.TemporaryDirectory(prefix='.render-', dir=root) as temporary:
        files = []
        for name, raw in payloads.items():
            path = Path(temporary) / name
            path.write_bytes(raw); path.chmod(0o600)
            files.append(dict(name=name, path=str(path), sha256=installation.sha(raw)))
        selection = installation.backend(stager, ['generation', '--root', str(root)], dict(id=plan['id'], files=files))
    verified = installation.backend(stager, ['inspect-generation', '--path', selection['path'], '--sha256', selection['sha256']])
    published = {entry['name']: {key: entry[key] for key in ('path', 'sha256')} for entry in verified['files']}
    if plan['harness'] == 'opencode':
        return dict(selection=selection, files=published, layout=layout,
                    native_trust='not-performed', refresh='not-performed', activation='not-performed')
    return dict(selection=selection, settings=published['hook-settings.json'], previous_settings=published['previous-settings.json'],
                native_trust='not-performed', refresh='not-performed', activation='not-performed')


def publish_agy(argv, raw):
    """Forward one explicit publication to an independently pinned Go image."""
    parser = argparse.ArgumentParser(prog='stage_lifecycle_hooks.py publish-agy')
    parser.add_argument('--stager', required=True)
    parser.add_argument('--stager-sha256', required=True)
    parser.add_argument('--account-home', required=True)
    parser.add_argument('--workspace', required=True)
    parser.add_argument('--layer', choices=('account', 'project'), required=True)
    parser.add_argument('--recovery-record')
    args = parser.parse_args(argv)
    for path in (args.stager, args.account_home, args.workspace):
        if not installation.canonical(path):
            raise ValueError('canonical tool, account home and workspace required')
    image = installation.read_selected(
        dict(path=args.stager, sha256=args.stager_sha256), 128 * 1024 * 1024)
    # Execute these verified bytes, rather than reopening a mutable tool path
    # after its digest check. The original package and both layers stay intact.
    with tempfile.TemporaryDirectory(prefix='cairn-agy-publisher-') as temporary:
        executable = Path(temporary) / 'cairn-stage-lifecycle'
        executable.write_bytes(image)
        executable.chmod(0o500)
        result = installation.run_owned([str(executable),
            'agy-layer', '--account-home', args.account_home,
            '--workspace', args.workspace, '--layer', args.layer,
            *(['--recovery-record', args.recovery_record] if args.recovery_record else []),
        ], payload=installation.encoded(installation.decoded(raw)), timeout=120)
        if result.returncode:
            raise RuntimeError('Agy publication refused; reconcile both hook layers: ' +
                               result.stderr.decode(errors='replace'))
        return installation.decoded(result.stdout)


def publish_settings(argv, raw):
    """Merge staged Cairn hook rows into live settings and exchange atomically."""
    parser = argparse.ArgumentParser(prog='stage_lifecycle_hooks.py publish-settings')
    parser.add_argument('--stager', required=True)
    parser.add_argument('--stager-sha256', required=True)
    parser.add_argument('--target', required=True)
    parser.add_argument('--role', choices=('memory', 'coordination'))
    args = parser.parse_args(argv)
    for path in (args.stager, args.target):
        if not installation.canonical(path):
            raise ValueError('canonical tool and target settings path required')
    image = installation.read_selected(
        dict(path=args.stager, sha256=args.stager_sha256), 128 * 1024 * 1024)
    with tempfile.TemporaryDirectory(prefix='cairn-settings-publisher-') as temporary:
        executable = Path(temporary) / 'cairn-stage-lifecycle'
        executable.write_bytes(image)
        executable.chmod(0o500)
        result = installation.run_owned([str(executable),
            'settings-publish', '--target', args.target,
            *(['--role', args.role] if args.role else []),
        ], payload=installation.encoded(installation.decoded(raw)), timeout=120)
        if result.returncode:
            raise RuntimeError('settings publication refused; reconcile target settings: ' +
                               result.stderr.decode(errors='replace'))
        return installation.decoded(result.stdout)


def reverse_settings(argv):
    """Reverse one published settings exchange when no post-publication edit occurred."""
    parser = argparse.ArgumentParser(prog='stage_lifecycle_hooks.py reverse-settings')
    parser.add_argument('--stager', required=True)
    parser.add_argument('--stager-sha256', required=True)
    parser.add_argument('--record', required=True)
    parser.add_argument('--record-sha256', required=True)
    args = parser.parse_args(argv)
    for path in (args.stager, args.record):
        if not installation.canonical(path):
            raise ValueError('canonical tool and recovery record path required')
    image = installation.read_selected(
        dict(path=args.stager, sha256=args.stager_sha256), 128 * 1024 * 1024)
    with tempfile.TemporaryDirectory(prefix='cairn-settings-reverser-') as temporary:
        executable = Path(temporary) / 'cairn-stage-lifecycle'
        executable.write_bytes(image)
        executable.chmod(0o500)
        result = installation.run_owned([str(executable),
            'settings-reverse', '--record', args.record, '--record-sha256', args.record_sha256,
        ], timeout=120)
        if result.returncode:
            raise RuntimeError('settings reverse refused; reconcile target settings: ' +
                               result.stderr.decode(errors='replace'))
        return installation.decoded(result.stdout)


def main():
    def interrupted(*args):
        if sys.argv[1:2] == ['publish-agy']:
            raise installation.InstallationInterrupted('Agy publication interrupted; reconcile both hook layers')
        if sys.argv[1:2] in (['publish-settings'], ['reverse-settings']):
            raise installation.InstallationInterrupted('settings publication interrupted; reconcile recovery record')
        raise installation.InstallationInterrupted('hook staging interrupted; reconcile selected generation')
    signal.signal(signal.SIGTERM, interrupted)
    if sys.argv[1:2] == ['publish-agy']:
        raw = sys.stdin.buffer.read(1024 * 1024 + 1)
        if len(raw) > 1024 * 1024:
            raise ValueError('Agy publication plan exceeds 1 MiB')
        result = publish_agy(sys.argv[2:], raw)
        sys.stdout.buffer.write(installation.encoded(result) + b'\n')
        return
    if sys.argv[1:2] == ['publish-settings']:
        raw = sys.stdin.buffer.read(1024 * 1024 + 1)
        if len(raw) > 1024 * 1024:
            raise ValueError('settings publication plan exceeds 1 MiB')
        result = publish_settings(sys.argv[2:], raw)
        sys.stdout.buffer.write(installation.encoded(result) + b'\n')
        return
    if sys.argv[1:2] == ['reverse-settings']:
        result = reverse_settings(sys.argv[2:])
        sys.stdout.buffer.write(installation.encoded(result) + b'\n')
        return
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--stager', required=True)
    parser.add_argument('--root', required=True)
    args = parser.parse_args()
    raw = sys.stdin.buffer.read(1024 * 1024 + 1)
    if len(raw) > 1024 * 1024:
        raise ValueError('hook plan exceeds 1 MiB')
    if not installation.canonical(args.root):
        raise ValueError('canonical staging root required')
    result = stage(args.stager, Path(args.root), installation.decoded(raw))
    sys.stdout.buffer.write(installation.encoded(result) + b'\n')


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, RuntimeError, installation.subprocess.SubprocessError) as error:
        sys.stderr.write('hook staging failed: ' + str(error) + '\n')
        raise SystemExit(1)
