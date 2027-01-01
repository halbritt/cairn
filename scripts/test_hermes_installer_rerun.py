"""A plain rerun of install-hermes-integration.py on a configured profile (CAIRN-847).

A second run changes nothing it did not write. It keeps a pinned Cairn
executable, --messaging, other arguments and fields of the MCP entry, and a
lifecycle binding written by something else. It refuses a conflicting
connection or a binding it cannot keep before it writes any file.
"""
import hashlib
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location('hermes_installer_rerun', ROOT / 'scripts/install-hermes-integration.py')
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


def snapshot(*roots):
    """Every file's bytes and every link's target, without following links."""
    result = {}
    for root in roots:
        for p in sorted(root.rglob('*')):
            if p.is_symlink():
                result[str(p)] = ('link', str(p.readlink()))
            elif p.is_file():
                result[str(p)] = p.read_bytes()
    return result


class RerunTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.home = self.root / 'hermes'
        self.native_path = self.root / 'native.json'
        self.skill = self.root / 'skill.md'
        self.lifecycle = self.root / 'cairn-lifecycle'
        self.lifecycle.touch()
        self.skill.write_text('Fixture skill.')
        self.native = {
            'executable': str(self.root / 'bin/cairn'),
            'socket': str(self.root / 'cairn.sock'),
            'token_file': str(self.root / 'hermes.token'),
            'repo': '/fixture/collection',
        }
        self.native_path.write_text(json.dumps(self.native))

    def run_installer(self, *flags):
        argv = ['install-hermes-integration.py', '--hermes-home', str(self.home),
                '--native-config', str(self.native_path), '--skill', str(self.skill),
                '--cairn-lifecycle', str(self.lifecycle), '--claude', str(self.root / 'claude'),
                '--model', 'fixture-model', *flags]
        with patch.object(installer.sys, 'argv', argv), patch('builtins.print'):
            installer.main()

    def config(self):
        return json.loads((self.home / 'config.yaml').read_text())

    def write_config(self, config):
        (self.home / 'config.yaml').write_text(json.dumps(config, indent=2) + '\n')

    def configure_host(self):
        """A profile as proximal has it: messaging on, a pinned executable,
        no harness label, an extra argument and its own timeout."""
        self.run_installer('--messaging')
        config = self.config()
        server = config['mcp_servers']['cairn']
        server['command'] = str(self.root / 'executables/0123abcd/cairn')
        args = server['args']
        at = args.index('--client-harness')
        del args[at:at + 2]
        args += ['--documentarian']
        server['timeout'] = 45
        server['env'] = {'FIXTURE': 'kept'}
        config['unrelated'] = {'kept': True}
        self.write_config(config)
        return server

    def refuses_unchanged(self, message):
        before = snapshot(self.home)
        with self.assertRaisesRegex(ValueError, message):
            self.run_installer()
        self.assertEqual(snapshot(self.home), before)

    def test_plain_rerun_keeps_pinned_executable_messaging_and_arguments(self):
        configured = self.configure_host()
        self.run_installer()
        config = self.config()
        server = config['mcp_servers']['cairn']
        self.assertEqual(server['command'], configured['command'])
        self.assertTrue(installer.mcp_messaging_enabled(server['args']))
        self.assertEqual(server['args'].count('--messaging'), 1)
        self.assertIn('--documentarian', server['args'])
        self.assertEqual(server['args'][server['args'].index('--client-harness') + 1], 'hermes')
        self.assertEqual((server['timeout'], server['env']), (45, {'FIXTURE': 'kept'}))
        self.assertEqual(config['unrelated'], {'kept': True})

    def test_repeated_runs_change_nothing(self):
        self.configure_host()
        self.run_installer()
        record = str(self.home / 'cairn/installed.json')
        first = snapshot(self.home)
        for _ in range(2):
            self.run_installer()
            second = snapshot(self.home)
            # installed.json records the source revision; every other file is equal.
            self.assertEqual({k: v for k, v in second.items() if k != record},
                             {k: v for k, v in first.items() if k != record})
            self.assertEqual(json.loads(second[record])['files'], json.loads(first[record])['files'])

    def test_conflicting_connection_refuses_before_any_write(self):
        self.configure_host()
        for key, flag in (('socket', '--socket'), ('token_file', '--token-file'), ('repo', '--repo')):
            with self.subTest(flag=flag):
                native = dict(self.native, **{key: self.native[key] + '-other'})
                self.native_path.write_text(json.dumps(native))
                self.refuses_unchanged(flag)
        self.native_path.write_text(json.dumps(self.native))

    def test_lifecycle_binding_from_a_go_rollout_is_kept(self):
        self.configure_host()
        launcher = str(self.root / 'go-rollout/hermes/launch/memory')
        foreign = dict(commands={event: [launcher] for event in installer.HERMES_MEMORY_EVENTS},
                       engine_config=str(self.root / 'go-rollout/hermes/memory.json'))
        (self.home / 'cairn-lifecycle.json').write_text(json.dumps(foreign))
        self.refuses_unchanged('not written by this installer')

    def test_selected_generation_needs_the_same_selection(self):
        self.configure_host()
        selected = dict(commands={'SessionStart': ['/selected/launch']}, engine_config='/selected/memory.json',
                        lifecycle_selection=dict(path='/selected/manifest.json', sha256='a' * 64))
        (self.home / 'cairn-lifecycle.json').write_text(json.dumps(selected))
        self.refuses_unchanged('selected lifecycle generation')

    def test_edited_plugin_file_is_kept(self):
        self.configure_host()
        (self.home / 'plugins/cairn/controls.py').write_text('# the user changed this\n')
        self.refuses_unchanged('differs from the copy this installer recorded')

    def standalone_skill(self):
        """skills/cairn as a link to a standalone skill checkout, as a skill
        pack installs it, with the files this installer wrote."""
        standalone = self.root / 'standalone/skills/cairn'
        standalone.parent.mkdir(parents=True)
        (self.home / 'skills/cairn').rename(standalone)
        (self.home / 'skills/cairn').symlink_to(standalone)
        return standalone

    def test_linked_skill_directory_is_not_written_through(self):
        self.configure_host()
        standalone = self.standalone_skill()
        before = snapshot(self.home, standalone.parent)
        # The run would install another skill: it refuses, and the link,
        # the standalone files and the profile stay as they were.
        self.skill.write_text('Another skill.')
        with self.assertRaisesRegex(ValueError, 'skills/cairn is a symbolic link'):
            self.run_installer()
        self.assertEqual(snapshot(self.home, standalone.parent), before)

    def test_linked_skill_that_is_the_selected_skill_is_kept(self):
        self.configure_host()
        standalone = self.standalone_skill()
        linked = snapshot(standalone.parent)
        self.skill = self.home / 'skills/cairn/SKILL.md'
        self.run_installer()
        self.assertTrue((self.home / 'skills/cairn').is_symlink())
        self.assertEqual(snapshot(standalone.parent), linked)

    def test_linked_plugin_directory_and_files_are_refused(self):
        self.configure_host()
        outside = self.root / 'elsewhere'
        outside.mkdir()
        for name in ('plugins/cairn', 'plugins/cairn-controls/plugin.yaml', 'config.yaml', 'cairn-lifecycle.json'):
            with self.subTest(path=name):
                path = self.home / name
                moved = outside / name.replace('/', '-')
                path.rename(moved)
                path.symlink_to(moved)
                before = snapshot(self.home, outside)
                with self.assertRaisesRegex(ValueError, 'is a symbolic link'):
                    self.run_installer()
                self.assertEqual(snapshot(self.home, outside), before)
                path.unlink()
                moved.rename(path)
        self.run_installer()

    def test_a_previous_installer_binding_is_replaced(self):
        self.configure_host()
        lifecycle = json.loads((self.home / 'cairn-lifecycle.json').read_text())
        self.assertTrue(installer.installer_lifecycle_binding(self.home, lifecycle))
        staged = str(self.home / 'cairn/go-selection/generation/launch/memory')
        (self.home / 'cairn-lifecycle.json').write_text(json.dumps(dict(
            lifecycle, commands={e: [staged] for e in installer.HERMES_MEMORY_EVENTS})))
        self.run_installer()
        self.assertEqual(json.loads((self.home / 'cairn-lifecycle.json').read_text()), lifecycle)

    def test_installed_files_match_their_record(self):
        self.configure_host()
        self.run_installer()
        record = json.loads((self.home / 'cairn/installed.json').read_text())
        for name in installer.CAIRN_PLUGIN_FILES:
            self.assertEqual(record['files'][name], hashlib.sha256((self.home / name).read_bytes()).hexdigest())

    def test_upgrade_from_legacy_two_file_layout_succeeds_and_preserves_edit_guard(self):
        self.configure_host()
        # Rewrite the profile to simulate an older install that only shipped the two-file layout.
        legacy_files = {
            'plugins/cairn/__init__.py': b'# legacy register(ctx) cairn\n',
            'plugins/cairn/controls.py': b'# legacy controls\n',
            'plugins/cairn-controls/__init__.py': b'# legacy commands\n',
            'plugins/cairn-controls/controls.py': b'# legacy controls\n',
            'plugins/cairn-controls/plugin.yaml': b'name: cairn-controls\nversion: "1.0"\n',
        }
        for extra in ('plugins/cairn/provider.py', 'plugins/cairn/engine.py', 'plugins/cairn/plugin.yaml',
                      'plugins/cairn/README.md', 'plugins/cairn-controls/engine.py'):
            (self.home / extra).unlink(missing_ok=True)
        record = json.loads((self.home / 'cairn/installed.json').read_text())
        record['files'] = {k: v for k, v in record['files'].items() if not k.startswith('plugins/')}
        for rel, body in legacy_files.items():
            (self.home / rel).write_bytes(body)
            record['files'][rel] = hashlib.sha256(body).hexdigest()
        (self.home / 'cairn/installed.json').write_text(json.dumps(record))

        # Unedited legacy files upgrade cleanly to the SDK package layout.
        self.run_installer()
        for rel in installer.CAIRN_PLUGIN_FILES:
            self.assertTrue((self.home / rel).is_file(), f'missing upgraded file {rel}')
        upgraded = json.loads((self.home / 'cairn/installed.json').read_text())
        for rel in installer.CAIRN_PLUGIN_FILES:
            self.assertEqual(upgraded['files'][rel], hashlib.sha256((self.home / rel).read_bytes()).hexdigest())


class StagedMemoryTests(unittest.TestCase):
    """A rerun keeps the staged Go generation and its launcher paths while
    nothing it was staged from changed."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.home = self.root / 'hermes'
        (self.root / 'bin').mkdir()
        (self.root / 'bin/cairn-stage-lifecycle').write_bytes(b'stager')
        self.lifecycle = self.root / 'bin/cairn-lifecycle'
        self.lifecycle.write_bytes(b'x' * 2048)
        self.skill = self.root / 'skill.md'
        self.skill.write_text('Fixture skill.')
        self.native = self.root / 'native.json'
        self.native.write_text(json.dumps(dict(executable=str(self.root / 'bin/cairn'), socket=str(self.root / 's.sock'),
                                               token_file=str(self.root / 't.token'), repo='/fixture/collection')))
        self.staged = []

        def stage(stager, lifecycle, root, engine):
            generation = Path(root) / str(len(self.staged))
            generation.mkdir(parents=True)
            for name in ('memory', 'capture'):
                (generation / name).write_text('launcher')
            self.staged.append(engine)
            return dict(memory_launcher=str(generation / 'memory'), capture_launcher=str(generation / 'capture'))
        fake = types.SimpleNamespace(stage_unbound_go_memory=stage)
        patcher = patch.dict(sys.modules, {'coordination_config': fake})
        patcher.start()
        self.addCleanup(patcher.stop)

    def run_installer(self):
        argv = ['install-hermes-integration.py', '--hermes-home', str(self.home), '--native-config', str(self.native),
                '--skill', str(self.skill), '--cairn-lifecycle', str(self.lifecycle),
                '--claude', str(self.root / 'claude'), '--model', 'fixture-model']
        with patch.object(installer.sys, 'argv', argv), patch('builtins.print'):
            installer.main()
        return json.loads((self.home / 'cairn-lifecycle.json').read_text())

    def test_unchanged_inputs_keep_the_generation(self):
        first = self.run_installer()
        self.assertEqual(len(self.staged), 1)
        self.assertTrue(first['commands']['SessionStart'][0].startswith(str(self.home / 'cairn/go-selection')))
        for _ in range(2):
            self.assertEqual(self.run_installer(), first)
        self.assertEqual(len(self.staged), 1)

    def test_changed_inputs_or_missing_launchers_stage_again(self):
        first = self.run_installer()
        self.lifecycle.write_bytes(b'y' * 2048)  # an upgraded cairn-lifecycle
        changed = self.run_installer()
        self.assertEqual(len(self.staged), 2)
        self.assertNotEqual(changed, first)
        Path(changed['commands']['SessionStart'][0]).unlink()
        self.assertNotEqual(self.run_installer(), changed)
        self.assertEqual(len(self.staged), 3)


if __name__ == '__main__':
    unittest.main()
