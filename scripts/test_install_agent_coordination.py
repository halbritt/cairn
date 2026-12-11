"""Idle-wakeup installation covers the selected account home via the Herdr CLI, or skips Herdr for OpenCode."""
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
installer_spec = importlib.util.spec_from_file_location('coordination_installer', ROOT / 'scripts/install-agent-coordination.py')
installer = importlib.util.module_from_spec(installer_spec)
installer_spec.loader.exec_module(installer)

HERDR = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
root = pathlib.Path(__file__).parent
state = json.loads((root/'herdr.json').read_text())
args = sys.argv[1:]
if args[:2] == ['integration', 'status']:
    for line in state['status']:
        print(line)
elif args[:2] == ['integration', 'install']:
    with (root/'installs.jsonl').open('a') as file:
        file.write(json.dumps(dict(target=args[2], herdr_env=os.environ.get('HERDR_ENV'),
            herdr_socket=os.environ.get('HERDR_SOCKET_PATH'),
            CLAUDE_CONFIG_DIR=os.environ.get('CLAUDE_CONFIG_DIR'),
            ANTIGRAVITY_CLI_CONFIG_DIR=os.environ.get('ANTIGRAVITY_CLI_CONFIG_DIR'),
            HERMES_HOME=os.environ.get('HERMES_HOME')))+'\n')
    if state.get('install_fails'):
        print(state.get('install_error', 'herdr refused'), file=sys.stderr)
        raise SystemExit(1)
    state['status'] = state['after']
    (root/'herdr.json').write_text(json.dumps(state))
else:
    raise SystemExit('unexpected herdr command '+str(args))
'''


class IdleWakeupPreflight(unittest.TestCase):
    def fixture(self, status, after=None, install_fails=False, install_error='herdr refused'):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        herdr = root / 'herdr'
        herdr.write_text(HERDR)
        herdr.chmod(0o700)
        (root / 'herdr.json').write_text(json.dumps(
            dict(status=status, after=after if after is not None else status,
                 install_fails=install_fails, install_error=install_error)))
        return root, herdr

    def installs(self, root):
        path = root / 'installs.jsonl'
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def ensure(self, herdr, harness, settings, environment=None):
        with mock.patch.dict(os.environ, environment or {}):
            return installer.ensure_herdr_integration(herdr, harness, settings)

    def settings_file(self, root, *parts):
        path = root.joinpath(*parts)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()
        return path

    def test_claude_second_account_home_is_covered(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        home = root / '.claude-harm'
        settings = self.settings_file(root, '.claude-harm', 'settings.json')
        hook = home / 'hooks' / 'herdr-agent-state.sh'
        root2, herdr = self.fixture([f'claude: not installed ({hook})'],
                                    after=[f'claude: current (v9) ({hook})'])
        self.assertEqual(self.ensure(herdr, 'claude', settings,
                                     environment={'HERDR_ENV': '1', 'HERDR_SOCKET_PATH': '/tmp/foreign'}),
                         'claude')
        recorded = self.installs(root2)
        self.assertEqual(len(recorded), 1)
        self.assertEqual(recorded[0]['target'], 'claude')
        self.assertEqual(recorded[0]['CLAUDE_CONFIG_DIR'], str(home))
        self.assertIsNone(recorded[0]['herdr_env'])
        self.assertIsNone(recorded[0]['herdr_socket'])
        self.assertEqual(self.ensure(herdr, 'claude', settings), 'claude')
        self.assertEqual(len(self.installs(root2)), 1)  # current installs stay untouched

    def test_current_and_outdated_states(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        home = root / '.claude'
        settings = self.settings_file(root, '.claude', 'settings.json')
        hook = home / 'hooks' / 'herdr-agent-state.sh'
        root2, herdr = self.fixture([f'claude: current (v9) ({hook})'])
        self.assertEqual(self.ensure(herdr, 'claude', settings), 'claude')
        self.assertEqual(self.installs(root2), [])  # already current: no rewrite

        root3, herdr3 = self.fixture([f'claude: outdated (v8 < v9) ({hook})'],
                                     after=[f'claude: current (v9) ({hook})'])
        self.assertEqual(self.ensure(herdr3, 'claude', settings), 'claude')
        self.assertEqual([i['target'] for i in self.installs(root3)], ['claude'])

    def test_opencode_single_home_and_settings_mismatch(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        home = root / '.config' / 'opencode'
        home.mkdir(parents=True)
        plugin = home / 'plugins' / 'herdr-agent-state.js'
        root2, herdr = self.fixture([f'opencode: current (v11) ({plugin})'])
        elsewhere = root / 'elsewhere'
        elsewhere.mkdir()
        with self.assertRaises(RuntimeError) as caught:
            self.ensure(herdr, 'opencode', elsewhere)
        self.assertIn(str(home), str(caught.exception))
        self.assertEqual(self.installs(root2), [])

        root3, herdr3 = self.fixture([f'opencode: not installed ({plugin})'],
                                     after=[f'opencode: current (v11) ({plugin})'])
        self.assertEqual(self.ensure(herdr3, 'opencode', home), 'opencode')
        recorded = self.installs(root3)
        self.assertEqual([i['target'] for i in recorded], ['opencode'])

    def test_hermes_and_agy_use_their_home_overrides(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        hermes = root / '.hermes'
        hermes.mkdir()
        herdr_file = hermes / 'plugins' / 'herdr-agent-state' / '__init__.py'
        root2, herdr = self.fixture([f'hermes: not installed ({herdr_file})'],
                                    after=[f'hermes: current (v5) ({herdr_file})'])
        self.assertEqual(self.ensure(herdr, 'hermes', hermes), 'hermes')
        recorded = self.installs(root2)
        self.assertEqual(recorded[0]['target'], 'hermes')
        self.assertEqual(recorded[0]['HERMES_HOME'], str(hermes))

        agy_home = root / '.gemini' / 'config'
        settings = self.settings_file(root, '.gemini', 'config', 'hooks.json')
        agy_hook = agy_home / 'hooks' / 'herdr-agent-state.sh'
        root3, herdr3 = self.fixture([f'antigravity-cli: not installed ({agy_hook})'],
                                     after=[f'antigravity-cli: current (v3) ({agy_hook})'])
        self.assertEqual(self.ensure(herdr3, 'agy', settings), 'antigravity-cli')
        recorded = self.installs(root3)
        self.assertEqual(recorded[0]['target'], 'antigravity-cli')
        self.assertEqual(recorded[0]['ANTIGRAVITY_CLI_CONFIG_DIR'], str(agy_home))

    def test_codex_needs_no_herdr_integration(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        settings = self.settings_file(root, '.codex', 'hooks.json')
        root2, herdr = self.fixture(['claude: not installed (/nowhere/hooks/herdr-agent-state.sh)'])
        self.assertIsNone(self.ensure(herdr, 'codex', settings))
        self.assertEqual(self.installs(root2), [])

    def test_reported_integration_outside_the_selected_home_refuses(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        settings = self.settings_file(root, '.claude-harm', 'settings.json')
        foreign = root / '.claude' / 'hooks' / 'herdr-agent-state.sh'
        root2, herdr = self.fixture([f'claude: current (v9) ({foreign})'])
        with self.assertRaises(RuntimeError) as caught:
            self.ensure(herdr, 'claude', settings)
        self.assertIn('outside the selected account home', str(caught.exception))
        self.assertEqual(self.installs(root2), [])

    def test_install_failure_and_persistent_gap_report_manual_repair(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        settings = self.settings_file(root, '.claude-harm', 'settings.json')
        hook = root / '.claude-harm' / 'hooks' / 'herdr-agent-state.sh'
        root2, herdr = self.fixture([f'claude: not installed ({hook})'], install_fails=True,
                                    install_error='claude directory not found')
        with self.assertRaises(RuntimeError) as caught:
            self.ensure(herdr, 'claude', settings)
        self.assertIn('claude directory not found', str(caught.exception))
        self.assertIn(f'CLAUDE_CONFIG_DIR={settings.parent}', str(caught.exception))
        self.assertIn(f'{herdr} integration install claude', str(caught.exception))

        root3, herdr3 = self.fixture([f'claude: not installed ({hook})'])  # install leaves it missing
        with self.assertRaises(RuntimeError) as caught:
            self.ensure(herdr3, 'claude', settings)
        self.assertIn('after installation', str(caught.exception))
        self.assertIn('integration install claude', str(caught.exception))

    @unittest.skipUnless(shutil.which('herdr'), 'installed Herdr required for native configuration probe')
    def test_native_herdr_preserves_existing_hooks_in_an_isolated_account_home(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            settings = home/'settings.json'
            unrelated = dict(permissions=dict(allow=['Read']), hooks=dict(UserPromptSubmit=[
                dict(hooks=[dict(type='command', command='echo retained-owner-hook')])]))
            settings.write_text(json.dumps(unrelated))
            installer.ensure_herdr_integration(shutil.which('herdr'), 'claude', settings)
            actual = json.loads(settings.read_text())
            self.assertEqual(actual['permissions'], unrelated['permissions'])
            self.assertIn(unrelated['hooks']['UserPromptSubmit'][0], actual['hooks']['UserPromptSubmit'])
            self.assertTrue((home/'hooks/herdr-agent-state.sh').is_file())
            before = settings.read_bytes()
            installer.ensure_herdr_integration(shutil.which('herdr'), 'claude', settings)
            self.assertEqual(settings.read_bytes(), before)


INSTALLER = ROOT / 'scripts/install-agent-coordination.py'
TRAP_HERDR = '#!/bin/sh\necho "$0 $@" >> "$(dirname "$0")/herdr-was-run"\nexit 1\n'


class ScratchOpenCodeBinding(unittest.TestCase):
    """A scratch OpenCode directory wakes through the native bridge without Herdr (CAIRN-42)."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.temp = Path(temp.name).resolve()
        self.home = self.temp / 'home'
        self.bin = self.temp / 'bin'
        self.scratch = self.temp / 'scratch'
        for directory in (self.home / '.config/opencode/plugins', self.bin, self.scratch):
            directory.mkdir(parents=True)
        # Stand-ins for an unrelated installed OpenCode profile and for Herdr.
        (self.home / '.config/opencode/opencode.json').write_text('{"owner": "profile"}')
        (self.home / '.config/opencode/plugins/herdr-agent-state.js').write_text('// herdr plugin v11')
        self.trap = self.bin / 'herdr'
        self.trap.write_text(TRAP_HERDR)
        self.trap.chmod(0o700)
        self.cairn = self.bin / 'cairn'
        self.cairn.write_text('#!/bin/sh\nexit 0\n')
        self.cairn.chmod(0o700)
        self.cairn_lifecycle = self.bin / 'cairn-lifecycle'
        self.cairn_lifecycle.write_text('#!/bin/sh\nexit 0\n')
        self.cairn_lifecycle.chmod(0o700)
        self.token = self.scratch / 'agent.token'
        self.token.write_text('scratch-token')
        self.settings = self.scratch / 'opencode'
        self.root = self.scratch / 'root'

    def snapshot(self):
        return {str(path.relative_to(self.home)): path.read_bytes()
                for path in sorted(self.home.rglob('*')) if path.is_file()}

    def install(self, *extra, harness='opencode'):
        command = [sys.executable, '-B', str(INSTALLER), '--harness', harness, '--binding', 'scratch',
                   '--settings', str(self.settings), '--root', str(self.root), '--cairn', str(self.cairn),
                   '--socket', str(self.scratch / 'api.sock'), '--token-file', str(self.token),
                   '--repo', 'fixture:scratch', '--no-service', *extra]
        environment = dict(os.environ, HOME=str(self.home), PATH=f'{self.bin}:/usr/bin:/bin')
        for name in ('HERDR_ENV', 'HERDR_SOCKET_PATH', 'CAIRN_COORDINATION_CONFIG'):
            environment.pop(name, None)
        return subprocess.run(command, env=environment, capture_output=True, text=True, timeout=60)

    def binding(self):
        return json.loads((self.root / 'bindings/scratch.json').read_text())

    def test_no_herdr_installs_a_usable_scratch_binding_and_touches_nothing_else(self):
        before = self.snapshot()
        result = self.install('--native-delivery', '--idle-wakeup', '--opencode-cancel-trial', '--no-herdr')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Herdr was not consulted', result.stdout)
        self.assertFalse((self.bin / 'herdr-was-run').exists(), 'Herdr was run')
        self.assertEqual(self.snapshot(), before)  # the unrelated installed profile and HOME are unchanged
        self.assertTrue((self.settings / 'plugins/cairn-coordination.ts').is_file())
        self.assertTrue((self.settings / 'cairn-coordination.json').is_file())
        binding = self.binding()
        self.assertEqual((binding['harness'], binding['native_delivery'], binding['idle_wakeup'],
                          binding['opencode_cancel_enabled']), ('opencode', True, True, True))
        self.assertEqual(installer.engine.load_config(self.root / 'bindings/scratch.json')['idle_wakeup'], True)

    def test_no_herdr_without_no_service_refuses_before_install_or_shared_watcher(self):
        # The normal service installer targets a fixed shared unit even when
        # --root points at scratch. Never reach it through this isolated mode.
        argv = ['install-agent-coordination.py', '--harness', 'opencode', '--binding', 'scratch',
                '--settings', str(self.settings), '--root', str(self.root), '--cairn', str(self.cairn),
                '--socket', str(self.scratch / 'api.sock'), '--token-file', str(self.token),
                '--repo', 'fixture:scratch', '--native-delivery', '--idle-wakeup', '--no-herdr']
        before = self.snapshot()
        error = io.StringIO()
        with mock.patch.object(sys, 'argv', argv), mock.patch.object(sys, 'stderr', error), \
                mock.patch.object(sys, 'stdout', io.StringIO()), \
                mock.patch.object(installer, 'install_service') as shared_service, \
                self.assertRaises(SystemExit) as caught:
            installer.main()
        self.assertEqual(caught.exception.code, 2)
        self.assertIn('--no-herdr requires --no-service', error.getvalue())
        shared_service.assert_not_called()
        self.assertFalse((self.root / 'bindings').exists())
        self.assertFalse(self.settings.exists())
        self.assertEqual(self.snapshot(), before)

    def test_hermes_native_idle_wake_installs_the_watcher_without_herdr(self):
        settings = self.scratch / 'hermes'
        argv = ['install-agent-coordination.py', '--harness', 'hermes', '--binding', 'scratch',
                '--settings', str(settings), '--root', str(self.root), '--cairn', str(self.cairn),
                '--socket', str(self.scratch / 'api.sock'), '--token-file', str(self.token),
                '--repo', 'fixture:scratch', '--native-delivery', '--idle-wakeup', '--no-herdr']
        env = dict(HOME=str(self.home), PATH=f'{self.home}/.local/bin:{self.bin}:/usr/bin:/bin')
        with mock.patch.dict(os.environ, env), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(installer, 'install_service') as watcher, \
                mock.patch.object(installer, 'ensure_herdr_integration') as herdr:
            installer.main()
        watcher.assert_called_once_with(self.root, str(self.cairn), str(self.cairn_lifecycle))
        herdr.assert_not_called()
        config = installer.engine.load_config(self.root / 'bindings/scratch.json')
        self.assertIs(config['idle_wakeup'], True)
        self.assertIs(config['native_delivery'], True)
        self.assertTrue((settings / 'plugins/cairn-coordination/__init__.py').is_file())
        self.assertTrue((self.home / '.local/bin/cairn-inbox').is_file())

    def test_installed_scratch_binding_selects_the_bridge_wake_without_herdr(self):
        self.assertEqual(self.install('--native-delivery', '--idle-wakeup', '--opencode-cancel-trial',
                                      '--no-herdr').returncode, 0)
        engine = installer.engine
        config = engine.load_config(self.root / 'bindings/scratch.json')
        self.assertIs(config['idle_wakeup'], True)
        plugin_cfg = json.loads((self.settings / 'cairn-coordination.json').read_text())
        self.assertIn('commands', plugin_cfg)
        for event in ('TurnStart', 'TurnEnd', 'PostToolUse', 'ToolStart', 'ToolEnd', 'SessionEnd'):
            self.assertEqual(plugin_cfg['commands'][event][1:3], ['coordination', 'hook'])

    def test_without_the_flag_a_scratch_directory_is_refused_and_points_to_it(self):
        state = dict(status=[f'opencode: outdated (v10 < v11) ({self.home}/.config/opencode/plugins/herdr-agent-state.js)'],
                     after=[], install_fails=False)
        herdr = self.bin / 'herdr'
        herdr.write_text(HERDR)
        (self.bin / 'herdr.json').write_text(json.dumps(state))
        before = self.snapshot()
        result = self.install('--native-delivery', '--idle-wakeup')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('cannot be woken through Herdr', result.stderr)
        self.assertIn('--no-herdr', result.stderr)
        self.assertFalse((self.bin / 'installs.jsonl').exists(), 'Herdr install ran for an unrelated home')
        self.assertFalse((self.root / 'bindings').exists())
        self.assertEqual(self.snapshot(), before)

    def test_no_herdr_requires_a_supported_native_idle_wake_without_a_herdr_choice(self):
        for arguments, harness, message in (
                (('--native-delivery', '--idle-wakeup', '--no-herdr'), 'claude', '--no-herdr requires'),
                (('--native-delivery', '--no-herdr'), 'opencode', '--no-herdr requires'),
                (('--native-delivery', '--idle-wakeup', '--no-herdr', '--herdr', str(self.trap)), 'opencode', 'cannot be combined'),
                (('--idle-wakeup', '--no-herdr'), 'opencode', '--idle-wakeup requires --native-delivery')):
            with self.subTest(arguments=arguments, harness=harness):
                result = self.install(*arguments, harness=harness)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(message, result.stderr)
                self.assertFalse((self.root / 'bindings').exists())
        self.assertFalse((self.bin / 'herdr-was-run').exists())

    def test_default_herdr_install_is_unchanged_for_the_owner_home(self):
        # Herdr's own OpenCode home still gets the existing coverage, with the Herdr path recorded.
        home = self.home / '.config/opencode'
        (self.home / '.local/bin').mkdir(parents=True, exist_ok=True)
        herdr = self.bin / 'herdr'
        herdr.write_text(HERDR)
        (self.bin / 'herdr.json').write_text(json.dumps(dict(
            status=[f'opencode: current (v11) ({home}/plugins/herdr-agent-state.js)'], after=[], install_fails=False)))
        self.settings = home
        with mock.patch.dict(os.environ, {'PATH': f"{self.home / '.local/bin'}:{self.bin}:/usr/bin:/bin"}):
            command = [sys.executable, '-B', str(INSTALLER), '--harness', 'opencode', '--binding', 'scratch',
                       '--settings', str(self.settings), '--root', str(self.root), '--cairn', str(self.cairn),
                       '--socket', str(self.scratch / 'api.sock'), '--token-file', str(self.token),
                       '--repo', 'fixture:scratch', '--no-service', '--native-delivery', '--idle-wakeup']
            environment = dict(os.environ, HOME=str(self.home))
            for name in ('HERDR_ENV', 'HERDR_SOCKET_PATH', 'CAIRN_COORDINATION_CONFIG'):
                environment.pop(name, None)
            result = subprocess.run(command, env=environment, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Herdr opencode integration is current', result.stdout)
        self.assertEqual(self.binding()['idle_wakeup'], str(herdr.resolve()))


class BridgeOnlyIdleWakeConfig(unittest.TestCase):
    """`idle_wakeup: true` selects a supported native bridge."""

    def config(self, root, **override):
        values = dict(cairn=str(root / 'cairn'), socket=str(root / 'api.sock'), token_file=str(root / 'token'),
                      state_dir=str(root / 'state'), repo='fixture', binding='fixture', harness='opencode',
                      native_delivery=True, idle_wakeup=True)
        values.update(override)
        return values

    def test_native_bridges_accept_true_only_with_native_delivery(self):
        engine = installer.engine
        root = Path('/absolute')
        self.assertEqual(engine.validate_config(self.config(root))['idle_wakeup'], True)
        self.assertEqual(engine.validate_config(self.config(root, idle_wakeup='/usr/bin/herdr'))['idle_wakeup'], '/usr/bin/herdr')
        for override in (dict(harness='claude'), dict(harness='hermes', native_delivery=False), dict(harness='codex'), dict(native_delivery=False),
                         dict(idle_wakeup=False), dict(idle_wakeup='herdr'), dict(idle_wakeup=1)):
            with self.subTest(override=override), self.assertRaises(engine.CoordinationError) as caught:
                engine.validate_config(self.config(root, **override))
            self.assertEqual(caught.exception.code, 'INVALID_CONFIG')


class DisplayOnlyCuesConfig(unittest.TestCase):
    def test_display_only_cues_requires_boolean(self):
        config = dict(cairn='/fixture/cairn', socket='/fixture/api.sock', token_file='/fixture/token',
                      state_dir='/fixture/state', repo='fixture', binding='fixture',
                      harness='claude', native_delivery=True, display_only_cues=False)
        self.assertEqual(installer.engine.validate_config(config), config)
        for bad in (0, 1, 'false', None):
            with self.subTest(bad=bad), self.assertRaises(installer.engine.CoordinationError) as caught:
                installer.engine.validate_config(dict(config, display_only_cues=bad))
            self.assertEqual(caught.exception.code, 'INVALID_CONFIG')


class CompactInboxInstaller(unittest.TestCase):
    def test_notice_batch_requires_compact_native_binding(self):
        config = dict(cairn='/fixture/cairn', socket='/fixture/api.sock', token_file='/fixture/token',
                      state_dir='/fixture/state', repo='fixture', binding='fixture',
                      harness='codex', native_delivery=True, compact_inbox_version=1,
                      notice_batch_version=1)
        self.assertEqual(installer.engine.validate_config(config), config)
        for harness in ('claude', 'agy', 'opencode', 'hermes'):
            self.assertEqual(installer.engine.validate_config(dict(config, harness=harness))['harness'], harness)
        for override in (dict(notice_batch_version=True), dict(notice_batch_version=2),
                         dict(compact_inbox_version=0), dict(harness='unknown'),
                         dict(notice_digest_version=1),
                         dict(native_delivery=False)):
            with self.subTest(override=override), self.assertRaises(installer.engine.CoordinationError) as caught:
                installer.engine.validate_config(dict(config, **override))
            self.assertEqual(caught.exception.code, 'INVALID_CONFIG')

    def test_only_version_one_on_native_codex_or_claude_is_admitted(self):
        config = dict(cairn='/fixture/cairn', socket='/fixture/api.sock', token_file='/fixture/token',
                      state_dir='/fixture/state', repo='fixture', binding='fixture',
                      harness='codex', native_delivery=True, compact_inbox_version=1)
        self.assertEqual(installer.engine.validate_config(config), config)
        for harness in ('claude', 'agy', 'opencode', 'hermes'):
            self.assertEqual(installer.engine.validate_config(dict(config, harness=harness))['harness'], harness)
        for override in (dict(compact_inbox_version=True), dict(compact_inbox_version=0),
                         dict(compact_inbox_version=2), dict(harness='unknown'),
                         dict(native_delivery=False)):
            with self.subTest(override=override), self.assertRaises(installer.engine.CoordinationError) as caught:
                installer.engine.validate_config(dict(config, **override))
            self.assertEqual(caught.exception.code, 'INVALID_CONFIG')

    def test_launcher_hides_installed_paths_and_preserves_arguments(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / 'coordination'
            home = Path(directory) / 'home'
            root.mkdir()
            bin_dir = home / '.local/bin'
            bin_dir.mkdir(parents=True)
            fake_lc = Path(directory) / 'fake-cairn-lifecycle'
            fake_lc.write_text('#!/usr/bin/env python3\nimport json,os,sys\nprint(json.dumps(dict(root=os.environ.get("CAIRN_INBOX_ROOT"),argv=sys.argv[1:])))\n')
            fake_lc.chmod(0o700)
            with mock.patch.dict(os.environ, PATH=str(bin_dir) + os.pathsep + os.environ['PATH']):
                installer.install_compact_inbox_launcher(root, home, cairn_lifecycle=fake_lc)
                installer.install_compact_inbox_launcher(root, home, cairn_lifecycle=fake_lc)
                result = subprocess.run(['cairn-inbox', 'settle', 'abcd1234', 'handled'],
                                        capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(json.loads(result.stdout), dict(root=str(root),
                argv=['coordination', 'inbox', 'compact', 'settle', 'abcd1234', 'handled']))

    def test_active_pinned_recall_blocks_config_change_before_install(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            home = root / 'home'
            token = root / 'token'
            token.write_text('fixture')
            config_root = root / 'coordination'
            binding_dir = config_root / 'bindings'
            binding_dir.mkdir(parents=True)
            manifest = root / 'recall.json'
            manifest.write_text(json.dumps(dict(schema='cairn.inbox-recall-binding/1', enabled=True)))
            (binding_dir / 'fixture.json').write_text(json.dumps(dict(inbox_recall_binding=str(manifest))))
            command = [sys.executable, '-B', str(INSTALLER), '--harness', 'codex', '--binding', 'fixture',
                       '--settings', str(root / 'settings.json'), '--root', str(config_root),
                       '--cairn', sys.executable, '--socket', str(root / 'api.sock'),
                       '--token-file', str(token), '--no-service', '--native-delivery', '--compact-inbox']
            result = subprocess.run(command, env=dict(os.environ, HOME=str(home)),
                                    capture_output=True, text=True, timeout=5)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('manifest disabled', result.stderr)
            self.assertFalse((home / '.local/bin/cairn-inbox').exists())

    def _run_installer(self, home, coord_root, settings, token, *extra, harness='claude', binding='fixture'):
        bin_dir = home / '.local/bin'
        bin_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
        argv = ['install-agent-coordination.py', '--harness', harness, '--binding', binding,
                '--settings', str(settings), '--root', str(coord_root),
                '--cairn', sys.executable, '--socket', str(home / 'api.sock'),
                '--token-file', str(token), '--no-service', *extra]
        env = dict(os.environ, HOME=str(home), PATH=str(bin_dir) + os.pathsep + os.environ['PATH'])
        stdout, stderr = io.StringIO(), io.StringIO()
        code = 0
        with mock.patch.dict(os.environ, env, clear=True), \
                mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(sys, 'stdout', stdout), \
                mock.patch.object(sys, 'stderr', stderr), \
                mock.patch.object(installer.Path, 'home', return_value=home), \
                mock.patch.object(installer, 'trust_codex_hooks') as trust:
            try:
                installer.main()
            except SystemExit as exc:
                code = exc.code if isinstance(exc.code, int) else 1
        return code, stdout.getvalue(), stderr.getvalue(), trust

    def test_codex_and_claude_native_delivery_default_enable_compact_digest_and_auto_settle(self):
        for harness in ('codex', 'claude'):
            with self.subTest(harness=harness), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                home = root / 'home'
                home.mkdir(mode=0o700)
                token = root / 'token'
                token.write_text('fixture')
                token.chmod(0o600)
                coord_root = root / 'coordination'
                settings = home / ('.codex/hooks.json' if harness == 'codex' else '.claude/settings.json')
                settings.parent.mkdir(parents=True)
                code, _out, err, trust = self._run_installer(
                    home, coord_root, settings, token, '--native-delivery', harness=harness)
                self.assertEqual(code, 0, err)
                if harness == 'codex':
                    trust.assert_called_once()
                else:
                    trust.assert_not_called()
                cfg = json.loads((coord_root / 'bindings' / 'fixture.json').read_text())
                self.assertEqual(cfg['compact_inbox_version'], 1)
                self.assertEqual(cfg['notice_digest_version'], 1)
                self.assertEqual(cfg['notice_digest_window_seconds'], 300)
                self.assertEqual(cfg['notice_auto_settle_version'], 1)
                self.assertNotIn('notice_batch_version', cfg)
                self.assertTrue((home / '.local/bin/cairn-inbox').is_file())

    def test_opt_outs_and_reinstall_clear_previous_inbox_options(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            home = root / 'home'
            home.mkdir(mode=0o700)
            token = root / 'token'
            token.write_text('fixture')
            token.chmod(0o600)
            coord_root = root / 'coordination'
            settings = home / '.claude/settings.json'
            settings.parent.mkdir(parents=True)

            # 1. Default install enables all three.
            code, _, err, _ = self._run_installer(home, coord_root, settings, token, '--native-delivery')
            self.assertEqual(code, 0, err)

            # 2. Reinstall with --digest-window-seconds 0 clears digest while keeping compact + auto-settle.
            code, _, err, _ = self._run_installer(
                home, coord_root, settings, token, '--native-delivery', '--digest-window-seconds', '0')
            self.assertEqual(code, 0, err)
            cfg = json.loads((coord_root / 'bindings' / 'fixture.json').read_text())
            self.assertEqual(cfg['compact_inbox_version'], 1)
            self.assertEqual(cfg['notice_auto_settle_version'], 1)
            self.assertNotIn('notice_digest_version', cfg)
            self.assertNotIn('notice_digest_window_seconds', cfg)

            # 3. Reinstall with --notice-batch enables batch + clears digest.
            code, _, err, _ = self._run_installer(
                home, coord_root, settings, token, '--native-delivery', '--notice-batch')
            self.assertEqual(code, 0, err)
            cfg = json.loads((coord_root / 'bindings' / 'fixture.json').read_text())
            self.assertEqual(cfg['compact_inbox_version'], 1)
            self.assertEqual(cfg['notice_batch_version'], 1)
            self.assertEqual(cfg['notice_auto_settle_version'], 1)
            self.assertNotIn('notice_digest_version', cfg)

            # 4. Reinstall with --no-compact-inbox --no-auto-settle-action-none clears all inbox keys.
            code, _, err, _ = self._run_installer(
                home, coord_root, settings, token, '--native-delivery',
                '--no-compact-inbox', '--no-auto-settle-action-none')
            self.assertEqual(code, 0, err)
            cfg = json.loads((coord_root / 'bindings' / 'fixture.json').read_text())
            for key in installer.INBOX_OPTION_KEYS:
                self.assertNotIn(key, cfg)

            # 5. Reinstall with --no-notice-digest omits only digest keys.
            code, _, err, _ = self._run_installer(
                home, coord_root, settings, token, '--native-delivery', '--no-notice-digest')
            self.assertEqual(code, 0, err)
            cfg = json.loads((coord_root / 'bindings' / 'fixture.json').read_text())
            self.assertEqual(cfg['compact_inbox_version'], 1)
            self.assertEqual(cfg['notice_auto_settle_version'], 1)
            self.assertNotIn('notice_digest_version', cfg)
            self.assertNotIn('notice_digest_window_seconds', cfg)
            self.assertNotIn('notice_batch_version', cfg)

    def test_conflicting_flags_non_native_and_opencode_defaults(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            home = root / 'home'
            home.mkdir(mode=0o700)
            token = root / 'token'
            token.write_text('fixture')
            token.chmod(0o600)
            coord_root = root / 'coordination'
            settings = home / '.claude/settings.json'
            settings.parent.mkdir(parents=True)

            # Non-native codex install does not enable compact/digest/auto-settle;
            # supported native installs (including agy, opencode, hermes) default-enable them and honor opt-outs.
            code, _, err, _ = self._run_installer(
                home, coord_root, home / '.codex/hooks.json', token, harness='codex', binding='codex-plain')
            self.assertEqual(code, 0, err)
            codex_plain = json.loads((coord_root / 'bindings' / 'codex-plain.json').read_text())
            for key in installer.INBOX_OPTION_KEYS:
                self.assertNotIn(key, codex_plain)

            (home / '.config/opencode').mkdir(parents=True, exist_ok=True)
            (home / '.hermes').mkdir(parents=True, exist_ok=True)
            for h_name, h_settings, b_name in (
                ('opencode', home / '.config/opencode', 'oc-native'),
                ('agy', home / '.gemini/antigravity/hooks.json', 'agy-native'),
                ('hermes', home / '.hermes', 'hermes-native'),
            ):
                code, _, err, _ = self._run_installer(
                    home, coord_root, h_settings, token, '--native-delivery',
                    harness=h_name, binding=b_name)
                self.assertEqual(code, 0, err)
                h_cfg = json.loads((coord_root / 'bindings' / f'{b_name}.json').read_text())
                self.assertEqual(h_cfg['compact_inbox_version'], 1)
                self.assertEqual(h_cfg['notice_digest_version'], 1)
                self.assertEqual(h_cfg['notice_digest_window_seconds'], 300)
                self.assertEqual(h_cfg['notice_auto_settle_version'], 1)
                self.assertNotIn('notice_batch_version', h_cfg)

            code, _, err, _ = self._run_installer(
                home, coord_root, home / '.config/opencode', token, '--native-delivery',
                '--no-compact-inbox', '--no-auto-settle-action-none',
                harness='opencode', binding='oc-native')
            self.assertEqual(code, 0, err)
            oc_opt_out = json.loads((coord_root / 'bindings' / 'oc-native.json').read_text())
            for key in installer.INBOX_OPTION_KEYS:
                self.assertNotIn(key, oc_opt_out)

            bad_cases = [
                ('--native-delivery', '--compact-inbox', '--no-compact-inbox'),
                ('--native-delivery', '--notice-digest', '--no-notice-digest'),
                ('--native-delivery', '--auto-settle-action-none', '--no-auto-settle-action-none'),
                ('--native-delivery', '--notice-batch', '--notice-digest'),
                ('--native-delivery', '--no-compact-inbox', '--notice-batch'),
                ('--native-delivery', '--no-compact-inbox', '--notice-digest'),
                ('--native-delivery', '--notice-digest', '--digest-window-seconds', '0'),
                ('--native-delivery', '--no-notice-digest', '--digest-window-seconds', '120'),
            ]
            for flags in bad_cases:
                with self.subTest(flags=flags):
                    code, _, _err, _ = self._run_installer(home, coord_root, settings, token, *flags)
                    self.assertEqual(code, 2)

            # --session cannot combine with --no-* opt-outs.
            code, _, err, _ = self._run_installer(
                home, coord_root, settings, token, '--native-delivery', binding='claude-s')
            self.assertEqual(code, 0, err)
            for flag in ('--no-compact-inbox', '--no-notice-digest', '--no-auto-settle-action-none'):
                with self.subTest(session_flag=flag):
                    argv = ['install-agent-coordination.py', '--binding', 'claude-s',
                            '--root', str(coord_root), '--session', 'sess-1', flag]
                    stderr = io.StringIO()
                    with mock.patch.object(sys, 'argv', argv), \
                            mock.patch.object(sys, 'stderr', stderr), \
                            self.assertRaises(SystemExit) as caught:
                        installer.main()
                    self.assertEqual(caught.exception.code, 2)
                    self.assertIn('cannot be combined with --session or --agent-id', stderr.getvalue())


if __name__ == '__main__':
    unittest.main()
