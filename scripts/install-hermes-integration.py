#!/usr/bin/env python3
"""Install Cairn tools, skill and lifecycle provider into one Hermes profile."""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

import yaml

ROOT = Path(__file__).resolve().parents[1]
BUNDLED_SKILL = ROOT / 'skills/cairn/SKILL.md'
# SHA-256 of each skills/cairn/SKILL.md this repository shipped before
# installed.json recorded the skill's source. A profile skill with one of
# these hashes is an unedited earlier bundled copy.
EARLIER_BUNDLED_SKILLS = frozenset((
    '95f16c604d612339a4e3a69304b1d5429d7df6a567400823a3ba0a8d08019048',
    'fd717fc2b7d691f0b5dffb39ca22a6e62519beb9d2013733714be5814f67d326',
    'e9d40c8a479cd25586244811485d53852a6aea62edcafba464f79b283239623b',
    '7c3bdc4df1189517704921376e487c090a426c3770778f7c2fe072d3b1dd6e6b',
))
HERMES_MEMORY_EVENTS = ('SessionStart', 'UserPromptSubmit', 'PostToolUse', 'PostToolUseFailure', 'PreCompact', 'SessionEnd')
RETIRED_BUNDLE_FILES = (
    'lifecycle-bundle.json', 'lifecycle_bundle.py', 'memory.py', 'coordination.py',
    'inbox_recall.py', 'inbox_binding.py', 'grant_ledger.py', 'transcript_recovery.py',
    'unix_peer_transport.py', 'wake_transport.py', 'process_scan.py', 'codex_queue.py',
    'claude_channel.py', 'opencode_queue.py', 'hermes_queue.py', 'recall_dispatch.py',
    'hook_admission.py', 'native_session.py',
)


def resolve_cairn_lifecycle(cairn_executable, explicit=None):
    if explicit:
        path = Path(explicit).resolve()
        if not path.is_file():
            raise ValueError(f'cairn-lifecycle executable does not exist: {path}')
        return str(path)
    sibling = Path(cairn_executable).resolve().with_name('cairn-lifecycle')
    for candidate in (sibling, shutil.which('cairn-lifecycle'), ROOT / 'bin/cairn-lifecycle'):
        if candidate and Path(candidate).is_file():
            return str(Path(candidate).resolve())
    raise ValueError('installed cairn-lifecycle executable is required')


# Engine-config retention helpers. They were shared with the retired direct
# Claude/Codex/OpenCode memory-hook installers; Hermes is their only caller.
def retain_model_overrides(config, existing_path, preview_model=None, recall_model=None):
    existing = json.loads(existing_path.read_text()) if existing_path.exists() else {}
    result = dict(config)
    for key, supplied in (("preview_model", preview_model), ("recall_model", recall_model)):
        if supplied is None and key not in existing:
            continue
        value = supplied if supplied is not None else existing.get(key)
        if (not isinstance(value, str) or not value or value != value.strip()
                or len(value) > 256
                or any(char.isspace() or ord(char) < 32 or 127 <= ord(char) <= 159 for char in value)):
            raise ValueError(f"invalid lifecycle {key}: expected a nonempty model name without whitespace or controls")
        result[key] = value
    return result


def retain_recall_mode(config, existing_path, recall_mode=None):
    existing = json.loads(existing_path.read_text()) if existing_path.exists() else {}
    result = dict(config)
    if recall_mode is None and 'recall_mode' not in config and 'recall_mode' not in existing:
        return result  # Absence retains the ambient default.
    mode = recall_mode if recall_mode is not None else config.get('recall_mode', existing.get('recall_mode'))
    if mode not in ('ambient', 'agent_tools'):
        raise ValueError('invalid lifecycle recall_mode: expected ambient or agent_tools')
    result['recall_mode'] = mode
    return result


def retain_capture_observations(config, existing_path):
    existing = json.loads(existing_path.read_text()) if existing_path.exists() else {}
    result = dict(config)
    value = result.get('capture_observations', existing.get('capture_observations'))
    if value is not None:
        if type(value) is not bool:
            raise ValueError('capture_observations must be a boolean')
        result['capture_observations'] = value
    return result


def retain_inbox_binding(config, existing_path):
    """Require a disabled binding before an explicit installed-runtime upgrade."""
    existing = json.loads(existing_path.read_text()) if existing_path.exists() else {}
    result = dict(existing)
    result.update(config)
    if "state_dir" in existing:
        result["state_dir"] = existing["state_dir"]
    binding = existing.get("inbox_recall_binding") or result.get("inbox_recall_binding")
    if binding:
        if result.get("inbox_recall_binding", binding) != binding:
            raise ValueError("lifecycle reinstall cannot replace the recall binding")
        manifest = json.loads(Path(binding).read_text())
        if manifest.get("enabled") is not False:
            raise ValueError("disable the recall binding before reinstalling; repin and validate before re-enabling")
        result["inbox_recall_binding"] = binding
    return result


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False, encoding="utf-8") as out:
        temporary = Path(out.name)
        try:
            json.dump(value, out, indent=2, ensure_ascii=False)
            out.write("\n")
            out.close()
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)



def selected_memory(selection, stager):
    """Render Hermes argv using the existing inspected R-02 selection.

    Foundation remains the runtime validator. The shared installer inspects
    immutable material; its existing launcher producer supplies literal L.
    """
    spec = importlib.util.spec_from_file_location('hermes_hook_installer', ROOT / 'scripts/stage_lifecycle_hooks.py')
    hooks = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(hooks)
    installation = hooks.installation
    if not installation.canonical(stager):
        raise ValueError('canonical selected stager required')
    inspected = installation.inspect(stager, selection)
    receipt = hooks.selected_data(inspected['receipt'])
    profile = hooks.selected_data(receipt['memory_config'])
    if profile.get('harness') != 'hermes':
        raise ValueError('selected memory profile must be Hermes')
    profiles = [profile, *(hooks.selected_data(pin) for pin in receipt['coordination_configs'])]
    if any(config.get('inbox_recall_binding') for config in profiles):
        raise ValueError('checked Hermes memory requires unbound profiles')
    generation = installation.backend(stager, ['inspect-generation', '--path', selection['path'],
                                               '--sha256', selection['sha256']])
    member = next(item for item in generation['files'] if item['name'] == 'selection.json')
    metadata = hooks.selected_data({key: member[key] for key in ('path', 'sha256')})
    commands = {}
    for entry, timeout, events in (
            ('memory', 13, ('SessionStart', 'UserPromptSubmit', 'PostToolUse', 'PostToolUseFailure')),
            ('memory-capture', 150, ('PreCompact', 'SessionEnd'))):
        vector = metadata['anchors']['memory:0:' + str(timeout)]['vector']
        for flag, expected in (('--role', 'memory'), ('--config', receipt['memory_config']['path']),
                               ('--hook-timeout', str(timeout))):
            if vector.count(flag) != 1 or vector[vector.index(flag) + 1:][:1] != [expected]:
                raise ValueError('selected launch anchor differs from Hermes memory row')
        argv = hooks.checked_go_launcher(stager, receipt['binary']['path'], entry, vector)
        commands.update({event: list(argv) for event in events})
    return dict(commands=commands, engine_config=receipt['memory_config']['path'],
                lifecycle_selection=selection, receipt=inspected['receipt'], binary=receipt['binary'])


def default_skill(home):
    """Choose the skill to install when none is named.

    An unedited copy that this installer put there is upgraded to the bundled
    skill. Any other profile skill is the user's and stays, and so does any
    reference file the installer did not write.
    """
    existing = home / 'skills/cairn/SKILL.md'
    if not existing.is_file():
        return BUNDLED_SKILL
    try:
        record = json.loads((home / 'cairn/installed.json').read_text())
    except (OSError, ValueError):
        record = {}
    record = record if isinstance(record, dict) else {}
    files = record.get('files') if isinstance(record.get('files'), dict) else {}
    def unchanged(name):
        path = home / name
        return path.is_file() and hashlib.sha256(path.read_bytes()).hexdigest() == files.get(name)
    if 'skill_source' not in record:
        # Installs before the field existed wrote SKILL.md only.
        files = {}
        ours = hashlib.sha256(existing.read_bytes()).hexdigest() in EARLIER_BUNDLED_SKILLS
    elif record['skill_source'] == 'bundled':
        ours = unchanged('skills/cairn/SKILL.md') and all(
            unchanged(name) for name in files if name.startswith('skills/cairn/'))
    else:
        ours = False
    references = existing.parent / 'references'
    if ours and references.is_dir():
        ours = all(unchanged(f'skills/cairn/references/{path.name}') for path in references.iterdir())
    return BUNDLED_SKILL if ours else existing


def mcp_messaging_enabled(args):
    if not isinstance(args, list) or args[:1] != ['mcp']:
        return False
    enabled = False
    flags = iter(args[1:])
    for arg in flags:
        if not isinstance(arg, str) or not arg.startswith('-') or arg in ('-', '--'):
            break
        flag, equals, value = arg.removeprefix('-').removeprefix('-').partition('=')
        if flag == 'messaging':
            enabled = not equals or value in ('1', 't', 'T', 'true', 'True', 'TRUE')
        elif not equals and flag not in ('codex-thread', 'documentarian'):
            # Other Cairn MCP flags take a value, which may itself start with '-'.
            next(flags, None)
    return enabled


# Flags this installer gives `cairn mcp`, each with a value. A rerun writes
# them again. The connection flags must keep their values: a different
# socket, token file or collection is refused, not overwritten.
INSTALLER_MCP_FLAGS = ('--socket', '--token-file', '--repo', '--task', '--run', '--search-view',
                       '--tool-profile', '--client-harness')
CONNECTION_FLAGS = ('--socket', '--token-file', '--repo')
CAIRN_PLUGIN_FILES = ('plugins/cairn/__init__.py', 'plugins/cairn/controls.py', 'plugins/cairn-controls/__init__.py',
                      'plugins/cairn-controls/controls.py', 'plugins/cairn-controls/plugin.yaml')


def split_mcp_args(args):
    """Installer flag values and every other argument, in order, from `cairn mcp` arguments."""
    values, others = {}, []
    rest = list(args[1:])
    while rest:
        arg = rest.pop(0)
        flag, equals, value = arg.partition('=') if isinstance(arg, str) else (arg, '', '')
        if flag in INSTALLER_MCP_FLAGS:
            if not equals:
                value = rest.pop(0) if rest else None
            values.setdefault(flag, []).append(value)
        elif flag == '--messaging':
            continue
        else:
            others.append(arg)
    return values, others


def merge_mcp_server(existing, command, args):
    """The Cairn MCP entry for this run, keeping what a configured profile chose.

    A rerun keeps the existing command, which may be a pinned executable,
    every argument and field the installer does not write, and an enabled
    --messaging. It refuses a socket, token file or collection that differs
    from this installation's."""
    if existing is None:
        return dict(command=command, args=list(args), timeout=30, connect_timeout=10)
    if not isinstance(existing, dict) or not isinstance(existing.get('args'), list) \
            or existing['args'][:1] != ['mcp'] or not isinstance(existing.get('command'), str) \
            or not existing['command']:
        raise ValueError('mcp_servers.cairn is not a Cairn MCP entry this installer can keep; '
                         'remove or correct it, then rerun')
    wanted, _ = split_mcp_args(args)
    current, others = split_mcp_args(existing['args'])
    drift = [flag for flag in CONNECTION_FLAGS if any(v != wanted[flag][0] for v in current.get(flag, []))]
    if drift:
        raise ValueError('mcp_servers.cairn.args sets ' + ', '.join(drift) + ' to another value than this '
                         'installation; correct the profile or the native configuration, then rerun')
    merged = [args[0]] + [a for a in args[1:] if a != '--messaging'] + others
    if '--messaging' in args:
        merged.append('--messaging')
    result = dict(existing, args=merged)
    result.setdefault('timeout', 30)
    result.setdefault('connect_timeout', 10)
    return result


def installer_lifecycle_binding(home, current):
    """Whether cairn-lifecycle.json has the form an unselected run of this installer writes."""
    if not isinstance(current, dict) or not set(current) <= {'commands', 'engine_config', 'binary'}:
        return False
    engine = str(home / 'cairn/engine.json')
    staged = home / 'cairn/go-selection'
    commands = current.get('commands')
    if current.get('engine_config') != engine or not isinstance(commands, dict) or not commands:
        return False
    for argv in commands.values():
        if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv):
            return False
        if argv[1:] == ['memory', '--config', engine]:
            continue
        if len(argv) == 1 and Path(argv[0]).is_relative_to(staged):
            continue
        return False
    return True


def staging_digest(engine, lifecycle_bin, stager_bin):
    """What a staged Go memory generation was made from."""
    digest = hashlib.sha256(json.dumps(engine, sort_keys=True).encode())
    for path in (lifecycle_bin, stager_bin):
        digest.update(hashlib.sha256(Path(path).read_bytes()).digest())
    return digest.hexdigest()


def reusable_staging(home, inputs, engine_path, lifecycle_bin):
    """The launchers of the generation an earlier run staged from the same
    inputs, while cairn-lifecycle.json still names them and they exist."""
    try:
        record = json.loads((home / 'cairn/installed.json').read_text())
        current = json.loads((home / 'cairn-lifecycle.json').read_text())
    except (OSError, ValueError):
        return None
    if not isinstance(record, dict) or record.get('staged_memory') != inputs or not isinstance(current, dict):
        return None
    commands = current.get('commands')
    if current != dict(commands=commands, engine_config=str(engine_path), binary=lifecycle_bin) \
            or not installer_lifecycle_binding(home, current):
        return None
    if not all(len(argv) == 1 and Path(argv[0]).is_file() for argv in commands.values()):
        return None
    return commands


def check_write_targets(home, paths):
    """Refuse, before any write, a path to be written through a symbolic link.

    A link at the path or at any directory between it and the profile, such
    as skills/cairn pointing at a standalone skill checkout, stays with what
    it points to."""
    for path in paths:
        current = home
        for part in Path(path).relative_to(home).parts:
            current = current / part
            if current.is_symlink():
                raise ValueError(f'{current} is a symbolic link; the installer does not write through links. '
                                 'Keep the current installation, or replace the link, then rerun')


def check_rerun(home, selected):
    """Refuse, before any write, to replace what this installer did not write."""
    path = home / 'cairn-lifecycle.json'
    if path.exists():
        try:
            current = json.loads(path.read_text())
        except ValueError as error:
            raise ValueError(f'{path} is not JSON; restore it before reinstalling') from error
        if isinstance(current, dict) and 'lifecycle_selection' in current:
            if selected is None or current['lifecycle_selection'] != selected['lifecycle_selection']:
                raise ValueError(f'{path} uses a selected lifecycle generation; rerun with the same '
                                 '--lifecycle-selection and --stager, or keep the current installation')
        elif not installer_lifecycle_binding(home, current):
            raise ValueError(f'{path} was not written by this installer, for example by a Go rollout; '
                             'it is kept. Remove that installation first, or keep it')
    try:
        record = json.loads((home / 'cairn/installed.json').read_text())
    except (OSError, ValueError):
        record = {}
    files = record.get('files') if isinstance(record, dict) and isinstance(record.get('files'), dict) else {}
    sources = dict(zip(CAIRN_PLUGIN_FILES, (
        ROOT / 'integrations/hermes/__init__.py', ROOT / 'integrations/hermes/controls.py',
        ROOT / 'integrations/hermes/commands.py', ROOT / 'integrations/hermes/controls.py',
        ROOT / 'integrations/hermes/commands-plugin.yaml')))
    for name, source in sources.items():
        target = home / name
        if not target.is_file():
            continue
        digest = hashlib.sha256(target.read_bytes()).hexdigest()
        if digest not in (files.get(name), hashlib.sha256(source.read_bytes()).hexdigest()):
            raise ValueError(f'{target} differs from the copy this installer recorded; '
                             'restore or remove it before reinstalling')


def install(home, native, claude, skill, model=None, preview_model=None, recall_model=None, recall_mode=None,
            *, lifecycle_selection=None, stager=None, cairn_lifecycle=None, messaging=False):
    if (lifecycle_selection is None) != (stager is None):
        raise ValueError('lifecycle selection and stager must be supplied together')
    if lifecycle_selection is not None and any(value is not None for value in (model, preview_model, recall_model, recall_mode)):
        raise ValueError('selected memory configuration is immutable; select model and recall settings in R-02 inputs')
    path = home / 'config.yaml'
    original = path.read_bytes() if path.exists() else b''
    config = yaml.safe_load(original) or {}
    if not isinstance(config, dict):
        raise ValueError('Hermes config must be a mapping')
    memory = config.setdefault('memory', {})
    if memory.get('provider') not in (None, '', 'cairn'):
        raise ValueError('Hermes already has an external memory provider; integration would replace it')
    # Validate inputs before changing the active profile.
    skill_body = skill.read_bytes()
    # A skill folder's references sit beside SKILL.md and are installed with it.
    references = ({path.name: path.read_bytes() for path in sorted((skill.parent / 'references').glob('*.md'))}
                  if skill.name == 'SKILL.md' else {})
    mcp_servers = config.setdefault('mcp_servers', {})
    existing = mcp_servers.get('cairn')
    messaging = messaging or (isinstance(existing, dict) and mcp_messaging_enabled(existing.get('args')))
    coordinator = home / 'skills/cairn-coordinator/SKILL.md'
    if messaging:
        coordinator_body = (coordinator if coordinator.is_file() else ROOT / 'skills/cairn-coordinator/SKILL.md').read_bytes()
    for key in ('executable', 'socket', 'token_file', 'repo'):
        if not isinstance(native.get(key), str) or not native[key]:
            raise ValueError(f'missing Cairn profile field: {key}')
    selected = selected_memory(lifecycle_selection, stager) if lifecycle_selection is not None else None
    lifecycle_bin = None if selected is not None else resolve_cairn_lifecycle(native['executable'], cairn_lifecycle)
    engine_path = home / 'cairn/engine.json'
    model_overrides = retain_model_overrides({}, engine_path, preview_model, recall_model)
    model_overrides = retain_recall_mode(model_overrides, engine_path, recall_mode)
    model_overrides = retain_capture_observations(model_overrides, engine_path)
    model_overrides = retain_inbox_binding(model_overrides, engine_path)
    check_rerun(home, selected)
    # Hermes shares one MCP connection within a profile. These are profile labels,
    # while automatic lifecycle operations use the actual Hermes session ID.
    label = 'hermes/profile/' + hashlib.sha256(str(home).encode()).hexdigest()[:16]
    # This installer writes the Hermes configuration, so it is the explicit
    # configuration that names the harness; `cairn mcp` never infers the label.
    args = [
        'mcp', '--socket', native['socket'], '--token-file', native['token_file'], '--repo', native['repo'],
        '--task', label, '--run', label, '--search-view', 'compact/1', '--tool-profile', 'compact/2',
        '--client-harness', 'hermes']
    if messaging:
        args.append('--messaging')
    server = merge_mcp_server(existing, native['executable'], args)
    skill_target = home / 'skills/cairn/SKILL.md'
    targets = [home / 'config.yaml', home / 'config.yaml.before-cairn', home / 'cairn-lifecycle.json',
               home / 'cairn/engine.json', home / 'cairn/installed.json', home / 'cairn/go-selection',
               home / 'cairn/go-selection-inputs', *(home / name for name in CAIRN_PLUGIN_FILES),
               *(home / 'plugins/cairn' / name for name in RETIRED_BUNDLE_FILES)]
    if not (skill_target.exists() and skill.resolve() == skill_target.resolve()):
        targets += [skill_target, *(home / 'skills/cairn/references' / name for name in references)]
    if messaging and not coordinator.exists():
        targets.append(coordinator)
    check_write_targets(home, targets)
    plugin = home / 'plugins/cairn'
    plugin.mkdir(parents=True, exist_ok=True, mode=0o700)
    for source, target in [(ROOT / 'integrations/hermes/__init__.py', plugin / '__init__.py'),
                           (ROOT / 'integrations/hermes/controls.py', plugin / 'controls.py')]:
        shutil.copyfile(source, target)
    for stale in RETIRED_BUNDLE_FILES:
        (plugin / stale).unlink(missing_ok=True)
    commands = home / 'plugins/cairn-controls'
    commands.mkdir(parents=True, exist_ok=True, mode=0o700)
    for source, name in [('commands.py', '__init__.py'), ('controls.py', 'controls.py'), ('commands-plugin.yaml', 'plugin.yaml')]:
        shutil.copyfile(ROOT / 'integrations/hermes' / source, commands / name)
    enabled = config.setdefault('plugins', {}).setdefault('enabled', [])
    if 'cairn-controls' not in enabled:
        enabled.append('cairn-controls')
    engine = dict(cairn=native['executable'], socket=native['socket'], token_file=native['token_file'],
                  repo=native['repo'], harness='hermes', semantic_fallback=True, claude=claude,
                  capture_observations=True,
                  state_dir=model_overrides.get('state_dir', str(home / 'cairn/state')))
    if model:
        engine['model'] = model
    if native.get('context'):
        engine['context'] = native['context']
    staged_inputs = None
    if selected is None:
        merged_engine = {**engine, **model_overrides}
        write_json(engine_path, merged_engine)
        stager_candidates = (
            Path(native['executable']).resolve().with_name('cairn-stage-lifecycle'),
            Path(lifecycle_bin).resolve().with_name('cairn-stage-lifecycle'),
            shutil.which('cairn-stage-lifecycle'),
            ROOT / 'bin/cairn-stage-lifecycle',
        )
        stager_bin = next((str(Path(c).resolve()) for c in stager_candidates if c and Path(c).is_file()), None)
        if stager_bin and not merged_engine.get('inbox_recall_binding') and Path(lifecycle_bin).stat().st_size > 1024:
            if str(ROOT / 'scripts') not in sys.path:
                sys.path.insert(0, str(ROOT / 'scripts'))
            staged_inputs = staging_digest(merged_engine, lifecycle_bin, stager_bin)
            default_commands = reusable_staging(home, staged_inputs, engine_path, lifecycle_bin)
            if default_commands is None:
                import coordination_config
                staged_go = coordination_config.stage_unbound_go_memory(
                    stager_bin, lifecycle_bin, home / 'cairn/go-selection', merged_engine)
                default_commands = {
                    event: [staged_go['capture_launcher'] if event in ('PreCompact', 'SessionEnd') else staged_go['memory_launcher']]
                    for event in HERMES_MEMORY_EVENTS
                }
        else:
            default_commands = {event: [lifecycle_bin, 'memory', '--config', str(engine_path)] for event in HERMES_MEMORY_EVENTS}
    else:
        default_commands = None
    write_json(home / 'cairn-lifecycle.json', selected if selected is not None else
                      dict(commands=default_commands, engine_config=str(engine_path), binary=lifecycle_bin))
    skill_dir = home / 'skills/cairn'
    skill_dir.mkdir(parents=True, exist_ok=True)
    target = skill_dir / 'SKILL.md'
    if skill.resolve() != target.resolve():
        target.write_bytes(skill_body)
        for name, body in references.items():
            (skill_dir / 'references').mkdir(exist_ok=True)
            (skill_dir / 'references' / name).write_bytes(body)
    skill_files = [target, *(skill_dir / 'references' / name for name in references)]
    if messaging:
        if not coordinator.exists():
            coordinator.parent.mkdir(parents=True, exist_ok=True)
            with coordinator.open('xb') as out:
                out.write(coordinator_body)
        skill_files.append(coordinator)
    mcp_servers['cairn'] = server
    memory['provider'] = 'cairn'
    backup = home / 'config.yaml.before-cairn'
    if not backup.exists():
        backup.write_bytes(original)
        backup.chmod(0o600)
    # Use the existing atomic writer: JSON is also valid YAML and preserves values.
    write_json(path, config)
    revision, modified = None, None
    try:
        revision = subprocess.check_output(['git','-C',str(ROOT),'rev-parse','HEAD'],text=True,stderr=subprocess.DEVNULL,timeout=5).strip()
        modified = bool(subprocess.check_output(['git','-C',str(ROOT),'status','--porcelain'],text=True,stderr=subprocess.DEVNULL,timeout=5))
    except (OSError,subprocess.SubprocessError):
        pass  # An archive install has hashes but no verified Git identity.
    write_json(home / 'cairn/installed.json', {
        'schema': 'cairn.hermes-install/2',
        'source_revision': revision, 'source_modified': modified,
        'selected_memory': selected,
        'skill_source': 'bundled' if skill.resolve() == BUNDLED_SKILL.resolve() else 'other',
        'lifecycle_binary': lifecycle_bin,
        'staged_memory': staged_inputs,
        'files': {str(p.relative_to(home)): hashlib.sha256(p.read_bytes()).hexdigest()
                  for p in (plugin / '__init__.py', plugin / 'controls.py',
                            commands / '__init__.py', commands / 'controls.py', commands / 'plugin.yaml', *skill_files)}})
    return config


def main():
    home = Path.home()
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--hermes-home', type=Path, default=home / '.hermes')
    parser.add_argument('--native-config', type=Path, default=home / '.config/opencode/cairn.json')
    parser.add_argument('--claude', default=shutil.which('claude'))
    parser.add_argument('--skill', type=Path, help='skill file to install (default: the bundled skill, '
                        'unless the profile has a skill that this installer did not put there unchanged)')
    parser.add_argument('--model')
    parser.add_argument('--preview-model')
    parser.add_argument('--recall-model')
    parser.add_argument('--recall-mode', choices=('ambient', 'agent_tools'),
                        help='optional recall path; omitted preserves the installed mode (default ambient)')
    parser.add_argument('--messaging', action='store_true',
                        help='expose Cairn messaging and campaign tools; omitted preserves an enabled flag')
    parser.add_argument('--lifecycle-selection', type=Path,
                        help='JSON path/sha256 descriptor for an existing immutable R-02 selection')
    parser.add_argument('--stager', help='approved immutable cairn-stage-lifecycle executable')
    parser.add_argument('--cairn-lifecycle', help='cairn-lifecycle executable for standard Go installation')
    args = parser.parse_args()
    if (args.lifecycle_selection is None) != (args.stager is None):
        parser.error('--lifecycle-selection and --stager must be supplied together')
    if not args.claude and args.lifecycle_selection is None:
        parser.error('installed Claude is required for selected capture')
    model = args.model
    if model is None and args.lifecycle_selection is None:
        settings = home / '.claude/settings.json'
        model = json.loads(settings.read_text()).get('model') if settings.exists() else None
    if args.skill is None:
        args.skill = default_skill(args.hermes_home)
    install(args.hermes_home.resolve(), json.loads(args.native_config.read_text()),
            str(Path(args.claude).absolute()) if args.claude else None,
            args.skill, model, args.preview_model, args.recall_model, args.recall_mode,
            lifecycle_selection=json.loads(args.lifecycle_selection.read_bytes()) if args.lifecycle_selection else None,
            stager=args.stager, cairn_lifecycle=args.cairn_lifecycle, messaging=args.messaging)
    if args.lifecycle_selection:
        print(f'Installed selected Hermes memory in {args.hermes_home}; validate it and start a fresh CLI.')
    else:
        print(f'Installed Cairn in {args.hermes_home}; start a fresh CLI and restart its gateway.')


if __name__ == '__main__':
    main()
