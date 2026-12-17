"""Hermes-specific selection over the existing R-02 immutable installer."""
import hashlib
import importlib.util
import json
import subprocess
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location('r03_hermes_installer', ROOT / 'scripts/install-hermes-integration.py')
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class SelectionInputTests(unittest.TestCase):
    def test_selected_cli_does_not_require_an_unselected_global_claude(self):
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary)
            native, selection, skill = home / 'native.json', home / 'selected.json', home / 'skill.md'
            native.write_text('{}')
            selected = dict(path='/selected/manifest.json', sha256='a' * 64)
            selection.write_text(json.dumps(selected))
            skill.write_text('Fixture skill.')
            argv = ['install-hermes-integration.py', '--hermes-home', str(home), '--native-config', str(native),
                    '--skill', str(skill), '--lifecycle-selection', str(selection), '--stager', '/selected/stager']
            with patch.object(installer.sys, 'argv', argv), patch.object(installer.shutil, 'which', return_value=None), \
                    patch.object(installer, 'install') as install, patch('builtins.print'):
                installer.main()
            self.assertEqual(install.call_args.kwargs['lifecycle_selection'], selected)
            self.assertIsNone(install.call_args.args[2])

    def test_incomplete_selected_input_refuses_before_profile_changes(self):
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary)
            config = home / 'config.yaml'
            config.write_bytes(b'{"unrelated":"retained"}\n')
            original = config.read_bytes()
            for selection, stager in (({}, None), (None, '/selected/stager')):
                with self.subTest(selection=selection, stager=stager):
                    with self.assertRaises(ValueError):
                        installer.install(home, {}, '', home / 'absent-skill',
                                          lifecycle_selection=selection, stager=stager)
                    self.assertEqual(config.read_bytes(), original)
                    self.assertEqual(sorted(p.name for p in home.iterdir()), ['config.yaml'])


class MessagingInstallTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.home = root / 'hermes'
        self.native = root / 'native.json'
        self.skill = root / 'skill.md'
        self.lifecycle = root / 'cairn-lifecycle'
        self.claude = root / 'claude'
        self.lifecycle.touch()
        self.skill.write_text('Fixture skill.')
        self.native.write_text(json.dumps({
            'executable': str(root / 'cairn'),
            'socket': str(root / 'cairn.sock'),
            'token_file': str(root / 'unused.token'),
            'repo': '/fixture/collection',
        }))

    def install(self, *flags, use_default=False):
        argv = [
            'install-hermes-integration.py', '--hermes-home', str(self.home),
            '--native-config', str(self.native),
            *([] if use_default else ['--skill', str(self.skill)]),
            '--cairn-lifecycle', str(self.lifecycle), '--claude', str(self.claude),
            '--model', 'fixture-model', *flags,
        ]
        with patch.object(installer.sys, 'argv', argv), patch('builtins.print'):
            installer.main()
        config = json.loads((self.home / 'config.yaml').read_text())
        return config['mcp_servers']['cairn']['args']

    def test_bundled_skill_and_profile_override(self):
        target = self.home / 'skills/cairn/SKILL.md'
        self.install(use_default=True)
        self.assertEqual(target.read_bytes(), (ROOT / 'skills/cairn/SKILL.md').read_bytes())
        target.write_text('Custom instructions')
        self.install(use_default=True)
        self.assertEqual(target.read_text(), 'Custom instructions')
        self.install()
        self.assertEqual(target.read_bytes(), self.skill.read_bytes())

    def test_bundled_skill_installs_its_references(self):
        self.install(use_default=True)
        names = sorted(p.name for p in (ROOT / 'skills/cairn/references').glob('*.md'))
        self.assertIn('events.md', names)
        manifest = json.loads((self.home / 'cairn/installed.json').read_text())
        for name in names:
            path = f'skills/cairn/references/{name}'
            self.assertEqual((self.home / path).read_bytes(), (ROOT / path).read_bytes())
            self.assertEqual(manifest['files'][path], hashlib.sha256((ROOT / path).read_bytes()).hexdigest())

    def newer_bundled_skill(self):
        skill = self.home.parent / 'newer/skills/cairn'
        (skill / 'references').mkdir(parents=True, exist_ok=True)
        (skill / 'SKILL.md').write_text('Newer bundled skill.')
        (skill / 'references/events.md').write_text('Newer events.')
        return patch.object(installer, 'BUNDLED_SKILL', skill / 'SKILL.md')

    def test_reinstall_upgrades_an_unedited_bundled_copy(self):
        self.install(use_default=True)
        with self.newer_bundled_skill():
            self.install(use_default=True)
        self.assertEqual((self.home / 'skills/cairn/SKILL.md').read_text(), 'Newer bundled skill.')
        self.assertEqual((self.home / 'skills/cairn/references/events.md').read_text(), 'Newer events.')
        self.assertEqual(json.loads((self.home / 'cairn/installed.json').read_text())['skill_source'], 'bundled')

    def test_reinstall_keeps_edited_or_custom_skills(self):
        target = self.home / 'skills/cairn/SKILL.md'
        reference = self.home / 'skills/cairn/references/events.md'
        self.install(use_default=True)
        reference.write_text('My own notes.')
        with self.newer_bundled_skill():
            self.install(use_default=True)
        self.assertEqual(target.read_bytes(), (ROOT / 'skills/cairn/SKILL.md').read_bytes())
        self.assertEqual(reference.read_text(), 'My own notes.')
        self.install()
        with self.newer_bundled_skill():
            self.install(use_default=True)
        self.assertEqual(target.read_bytes(), self.skill.read_bytes())
        self.assertEqual(json.loads((self.home / 'cairn/installed.json').read_text())['skill_source'], 'other')

    def test_reinstall_upgrades_a_copy_from_before_the_source_was_recorded(self):
        target = self.home / 'skills/cairn/SKILL.md'
        target.parent.mkdir(parents=True)
        target.write_text('Earlier bundled skill.')
        earlier = hashlib.sha256(b'Earlier bundled skill.').hexdigest()
        (self.home / 'cairn').mkdir()
        (self.home / 'cairn/installed.json').write_text(json.dumps(
            {'schema': 'cairn.hermes-install/2', 'files': {'skills/cairn/SKILL.md': earlier}}))
        with patch.object(installer, 'EARLIER_BUNDLED_SKILLS', frozenset((earlier,))):
            self.install(use_default=True)
        self.assertEqual(target.read_bytes(), (ROOT / 'skills/cairn/SKILL.md').read_bytes())
        self.assertTrue((self.home / 'skills/cairn/references/events.md').is_file())
        target.write_text('Earlier bundled skill, edited.')
        with patch.object(installer, 'EARLIER_BUNDLED_SKILLS', frozenset((earlier,))):
            self.install(use_default=True)
        self.assertEqual(target.read_text(), 'Earlier bundled skill, edited.')

    def test_reinstall_keeps_an_explicit_skill_with_earlier_bundled_text(self):
        target = self.home / 'skills/cairn/SKILL.md'
        self.skill.write_text('Earlier bundled skill.')
        earlier = frozenset((hashlib.sha256(b'Earlier bundled skill.').hexdigest(),))
        with patch.object(installer, 'EARLIER_BUNDLED_SKILLS', earlier):
            self.install()
            self.install(use_default=True)
        self.assertEqual(target.read_text(), 'Earlier bundled skill.')

    def test_legacy_upgrade_keeps_reference_files_the_user_wrote(self):
        target = self.home / 'skills/cairn/SKILL.md'
        reference = self.home / 'skills/cairn/references/events.md'
        reference.parent.mkdir(parents=True)
        target.write_text('Earlier bundled skill.')
        reference.write_text('My own events notes.')
        earlier = frozenset((hashlib.sha256(b'Earlier bundled skill.').hexdigest(),))
        with patch.object(installer, 'EARLIER_BUNDLED_SKILLS', earlier):
            self.install(use_default=True)
        self.assertEqual(target.read_text(), 'Earlier bundled skill.')
        self.assertEqual(reference.read_text(), 'My own events notes.')

    def test_earlier_bundled_hashes_match_the_repository_history(self):
        try:
            commits = subprocess.run(['git', '-C', str(ROOT), 'log', '--format=%H', '105125fd^..HEAD', '--',
                                      'skills/cairn/SKILL.md'], capture_output=True, text=True, check=True).stdout.split()
        except (OSError, subprocess.CalledProcessError):
            self.skipTest('no Git history for skills/cairn/SKILL.md')
        shipped = {hashlib.sha256(subprocess.run(['git', '-C', str(ROOT), 'show', f'{commit}:skills/cairn/SKILL.md'],
                                                 capture_output=True, check=True).stdout).hexdigest()
                   for commit in commits}
        self.assertLessEqual(installer.EARLIER_BUNDLED_SKILLS, shipped)

    def test_fresh_install_defaults_to_memory_only(self):
        args = self.install()
        self.assertEqual(args[0], 'mcp')
        self.assertNotIn('--messaging', args)

    def test_coordinator_follows_messaging_and_preserves_custom_skill(self):
        path = 'skills/cairn-coordinator/SKILL.md'
        target = self.home / path
        self.install(use_default=True)
        self.assertFalse(target.exists())
        self.install('--messaging', use_default=True)
        self.assertEqual(target.read_bytes(), (ROOT / path).read_bytes())
        target.write_text('Custom coordinator')
        self.install(use_default=True)
        self.assertEqual(target.read_text(), 'Custom coordinator')
        manifest = json.loads((self.home / 'cairn/installed.json').read_text())
        self.assertEqual(manifest['files'][path], hashlib.sha256(target.read_bytes()).hexdigest())

    def test_fresh_install_enables_explicit_messaging(self):
        self.assertEqual(self.install('--messaging').count('--messaging'), 1)

    def test_reinstall_preserves_messaging(self):
        self.install('--messaging')
        self.assertEqual(self.install().count('--messaging'), 1)

    def test_reinstall_respects_existing_boolean_flag_values(self):
        self.install()
        path = self.home / 'config.yaml'
        config = json.loads(path.read_text())
        args = config['mcp_servers']['cairn']['args']
        for existing, expected in (
                (['--messaging=true'], True),
                (['--messaging', '--messaging=false'], False),
                (['--task', '--messaging'], False)):
            with self.subTest(existing=existing):
                config['mcp_servers']['cairn']['args'] = [*args, *existing]
                path.write_text(json.dumps(config))
                self.assertEqual('--messaging' in self.install(), expected)


if __name__ == '__main__':
    unittest.main()
