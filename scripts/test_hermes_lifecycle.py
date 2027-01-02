"""Hermes boundary regressions that run without Hermes installed.

Disposable installed-layout and store-integration checks live in
test_lifecycle_integrations.py and scripts/test-postgres.sh.
"""
from contextlib import nullcontext
from dataclasses import dataclass
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import types
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
CAIRN_PKG = ROOT / 'integrations/hermes/cairn'

_STUB_TRIVIAL_RE = re.compile(
    r'^(yes|no|ok|okay|sure|thanks|thank you|y|n|yep|nope|yeah|nah|'
    r'hi|hey|hello|yo|sup|'
    r'continue|go ahead|do it|proceed|got it|cool|nice|great|done|next|lgtm|k)'
    r'[\s!?.:;,"\'~\u2018\u2019\u201c\u201d\u2014\u2013\u2026()\[\]{}<>*&^%$#@!+=`\u00a0]*$',
    re.IGNORECASE,
)


def _stub_is_trivial_prompt(text):
    stripped = (text or '').strip()
    if not stripped or stripped.startswith('/'):
        return True
    return bool(_STUB_TRIVIAL_RE.match(stripped))


@dataclass(frozen=True)
class _StubRecallStatus:
    provider_label: str
    count: int
    glyph: str = '🧠'


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _load_cairn_package(pkg_name='hermes_cairn_test'):
    """Load integrations/hermes/cairn with real hermes_sdk if available, else a minimal stub."""
    sdk_injected = {}
    if 'hermes_sdk' not in sys.modules:
        try:
            import hermes_sdk  # noqa: F401
            import hermes_sdk.memory  # noqa: F401
        except ImportError:
            sdk = types.ModuleType('hermes_sdk')
            sdk_memory = types.ModuleType('hermes_sdk.memory')

            class _StubPlugin:
                def __init__(self):
                    self.memory_factory = None

                def memory(self, factory):
                    self.memory_factory = factory

            sdk.Plugin = _StubPlugin
            sdk_memory.MemoryProvider = object
            sdk_memory.RecallStatus = _StubRecallStatus
            sdk_memory.is_trivial_prompt = _stub_is_trivial_prompt
            sdk_injected['hermes_sdk'] = sdk
            sdk_injected['hermes_sdk.memory'] = sdk_memory

    pkg = types.ModuleType(pkg_name)
    pkg.__path__ = [str(CAIRN_PKG)]
    pkg.__package__ = pkg_name
    sys.modules[pkg_name] = pkg

    with (patch.dict(sys.modules, sdk_injected) if sdk_injected else nullcontext()):
        controls = load_module(f'{pkg_name}.controls', CAIRN_PKG / 'controls.py')
        sys.modules[f'{pkg_name}.controls'] = controls
        engine = load_module(f'{pkg_name}.engine', CAIRN_PKG / 'engine.py')
        sys.modules[f'{pkg_name}.engine'] = engine
        provider = load_module(f'{pkg_name}.provider', CAIRN_PKG / 'provider.py')
        sys.modules[f'{pkg_name}.provider'] = provider
    return provider, engine, controls


provider_mod, engine_mod, controls_mod = _load_cairn_package()
# Backwards-compatible handle used by test_r03_hermes_commands.py
plugin = provider_mod
plugin.SELECTED_TIMEOUTS = engine_mod.SELECTED_TIMEOUTS
plugin.engine = engine_mod
plugin.controls = controls_mod
plugin.signal = signal


class HermesBoundaryTests(unittest.TestCase):
    def setUp(self):
        env_patch = patch.dict(os.environ, {}, clear=False)
        env_patch.start()
        self.addCleanup(env_patch.stop)
        os.environ.pop('CAIRN_LIFECYCLE_CHILD', None)
        os.environ.pop('CAIRN_LIFECYCLE_DISABLED', None)

        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name)
        commands = {ev: ['cairn-lifecycle', 'memory', '--config', 'engine.json'] for ev in engine_mod.SELECTED_TIMEOUTS}
        (self.home / 'cairn-lifecycle.json').write_text(json.dumps(dict(commands=commands, engine_config='engine.json')))
        self.provider = provider_mod.CairnProvider()
        self.provider.initialize(
            '20260913_120000_a/b',
            hermes_home=str(self.home),
            platform='slack',
            cwd=str(self.home),
        )
        self.addCleanup(self.provider.shutdown)

    def test_original_dialogue_excludes_sidecars_tools_reasoning_and_summaries(self):
        actual = engine_mod.dialogue([
            dict(role='user', content='Keep PostgreSQL.', api_content='injected secret'),
            dict(role='assistant', content='tool narration', tool_calls=[{}]),
            dict(role='tool', content='raw tool payload'),
            dict(role='assistant', content='Summary', _compressed_summary=True),
            dict(role='assistant', content='[CONTEXT SUMMARY]: earlier turns'),
            dict(role='assistant', content=[dict(type='thinking', thinking='hidden'), dict(type='text', text='Agreed.')]),
        ])
        self.assertEqual(actual, [dict(role='user', text='Keep PostgreSQL.'), dict(role='assistant', text='Agreed.')])
        self.assertLessEqual(
            len(json.dumps(engine_mod.dialogue([dict(role='user', content='é' * 30000)]),
                           ensure_ascii=False, separators=(',', ':')).encode()),
            24000,
        )

    def test_prefetch_returns_turn_context_once_and_never_leaks_across_sessions(self):
        self.provider.context = 'Cairn lifecycle memory: remembered'
        self.provider._pending_recall_count = 2
        self.assertEqual(self.provider.prefetch('query', session_id='other-conversation'), '')
        self.assertIsNone(self.provider.recall_status())
        first = self.provider.prefetch('query', session_id=self.provider.session_id)
        self.assertEqual(first, 'Cairn lifecycle memory: remembered')
        status = self.provider.recall_status()
        self.assertIsNotNone(status)
        self.assertEqual((status.provider_label, status.count), ('Cairn', 2))
        # Second call without a new on_turn_start returns empty and clears recall_status.
        self.assertEqual(self.provider.prefetch('query', session_id=self.provider.session_id), '')
        self.assertIsNone(self.provider.recall_status())

    def test_owner_turn_delivery_is_once_and_refreshes_next_turn(self):
        calls = []

        def run(command, payload, timeout=0):
            calls.append((payload['hook_event_name'], dict(payload)))
            return types.SimpleNamespace(
                returncode=0,
                stdout=json.dumps(dict(hookSpecificOutput=dict(additionalContext=f'version-{len(calls)}'))),
                stderr='',
            )

        with patch.object(provider_mod, 'run_engine', side_effect=run):
            for turn in (1, 2):
                self.provider.on_turn_start(turn, 'resume')
        self.assertEqual(len(calls), 3)
        self.assertEqual([c[0] for c in calls], ['SessionStart', 'UserPromptSubmit', 'UserPromptSubmit'])
        self.assertEqual(self.provider.prefetch('resume', session_id=self.provider.session_id), 'version-3')
        self.assertEqual(self.provider.prefetch('resume', session_id=self.provider.session_id), '')
        self.assertEqual(calls[0][1]['source'], 'startup')
        self.assertEqual(calls[1][1]['source'], 'resume')
        self.assertNotIn('retained_record_ids', calls[1][1])

    def test_hook_warnings_reach_the_user_once(self):
        shown = []
        self.provider.warning_callback = shown.append
        replies = {
            'SessionStart': {
                'systemMessage': 'Cairn could not save notes from an earlier session in the background: the selector failed. Details: /state/problem.json',
                'hookSpecificOutput': {'hookEventName': 'SessionStart', 'additionalContext': 'Tell the user: Cairn could not save notes'},
            },
            'UserPromptSubmit': {'hookSpecificOutput': {'additionalContext': 'recall'}},
            'PreCompact': {
                'systemMessage': "Cairn skipped saving this session's notes: its background worker did not start. Details: /state/skip.json",
                'cairn_status': {'last_capture': {'outcome': 'skipped'}},
            },
        }

        def run(command, payload, timeout):
            event = payload['hook_event_name']
            reply = replies.get(event, {})
            if event == 'SessionStart':
                replies['SessionStart'] = {}  # shown, so not repeated
            return types.SimpleNamespace(returncode=0, stdout=json.dumps(reply), stderr='')

        with patch.object(provider_mod, 'run_engine', side_effect=run), self.assertLogs(provider_mod.logger, level='WARNING') as logs:
            self.provider.on_turn_start(1, 'Check PostgreSQL schema')
            self.provider.on_pre_compress([dict(role='user', content='PRIVATE')])
            self.provider.on_turn_start(2, 'Check PostgreSQL schema again')
        self.assertEqual(shown, [
            'Cairn could not save notes from an earlier session in the background: the selector failed. Details: /state/problem.json',
            "Cairn skipped saving this session's notes: its background worker did not start. Details: /state/skip.json",
        ])
        self.assertEqual(self.provider.prefetch('Check PostgreSQL schema again', session_id=self.provider.session_id), 'recall')
        self.assertNotIn('PRIVATE', str(logs.output))

    def test_opt_out_and_child_run_do_not_recall(self):
        with patch.object(self.provider, 'invoke') as invoke, patch.dict(os.environ, CAIRN_LIFECYCLE_DISABLED='1'):
            self.provider.on_turn_start(1, 'Check PostgreSQL schema')
            invoke.assert_not_called()
        child = provider_mod.CairnProvider()
        child.initialize('child-sess', hermes_home=str(self.home), platform='cli', parent_session_id='parent', cwd=str(self.home))
        self.addCleanup(child.shutdown)
        with patch.object(child, 'invoke') as invoke:
            child.on_turn_start(1, 'Check PostgreSQL schema')
            invoke.assert_not_called()

    def test_failed_compaction_remains_retryable_and_diagnostic_has_no_payload(self):
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=1, stderr='PRIVATE', stdout='PRIVATE')) as run:
            with self.assertLogs(provider_mod.logger, level='WARNING') as logs:
                self.provider.on_pre_compress([dict(role='user', content='PRIVATE')])
                self.provider.on_session_end([dict(role='user', content='PRIVATE')])
        self.assertEqual(run.call_count, 3)
        self.assertNotIn('PRIVATE', str(logs.output))

    def test_status_tracks_failure_without_stale_recall_overwrite(self):
        original = [dict(role='user', content='PRIVATE selected work')]
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=1, stdout='PRIVATE')):
            with self.assertLogs(provider_mod.logger, level='WARNING'):
                self.provider.sync_turn('PRIVATE selected work', '', session_id=self.provider.session_id, messages=original)
        record = controls_mod.read_control(self.home, self.provider.control_key)
        self.assertTrue(record['pending'])
        self.assertEqual(record['last_capture']['outcome'], 'failed')
        self.assertNotIn('PRIVATE', json.dumps(record))
        response = dict(cairn_status=dict(last_recall=dict(outcome='empty', records=[]),
                                          last_capture=dict(outcome='saved', records=['obsolete'])))
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=0, stdout=json.dumps(response))):
            self.provider.invoke('UserPromptSubmit', prompt='resume')
        self.assertEqual(controls_mod.read_control(self.home, self.provider.control_key)['last_capture']['outcome'], 'failed')
        # Retrying via on_session_end succeeds and clears pending.
        response = dict(cairn_status=dict(last_capture=dict(outcome='saved', records=['confirmed'])))
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=0, stdout=json.dumps(response))):
            self.provider.on_session_end(original)
        record = controls_mod.read_control(self.home, self.provider.control_key)
        self.assertFalse(record['pending'])
        self.assertEqual(record['last_capture']['records'], ['confirmed'])

    def test_status_storage_failure_does_not_turn_success_into_failed_capture(self):
        with patch.object(provider_mod, 'change_control', side_effect=OSError('PRIVATE')), patch.object(
                provider_mod, 'run_engine', return_value=types.SimpleNamespace(
                    returncode=0, stdout=json.dumps(dict(cairn_status=dict(last_capture=dict(outcome='saved')))))):
            with self.assertLogs(provider_mod.logger, level='WARNING') as logs:
                result = self.provider.invoke('SessionEnd', messages=[])
                self.provider.capture_result(result)
        self.assertIsNotNone(result)
        self.assertFalse(self.provider.capture_pending)
        self.assertNotIn('PRIVATE', str(logs.output))

    def test_timeout_kills_engine_and_selector_child(self):
        pidfile = self.home / 'child.pid'
        command = [
            sys.executable, '-c',
            'import os,subprocess,sys,time,pathlib; p=subprocess.Popen([sys.executable,"-c","import time; time.sleep(60)"]); '
            't=pathlib.Path(sys.argv[1]+".tmp"); t.write_text(str(p.pid)); os.replace(t,sys.argv[1]); time.sleep(60)',
            str(pidfile),
        ]
        started = time.monotonic()
        with self.assertRaises(subprocess.TimeoutExpired):
            engine_mod.run_engine(command, {}, timeout=1)
        self.assertLess(time.monotonic() - started, 6)
        self.assertTrue(pidfile.exists())
        status = Path('/proc') / pidfile.read_text() / 'stat'
        deadline = time.monotonic() + 3
        while True:
            try:
                state = status.read_text().split()[2]
            except (FileNotFoundError, ProcessLookupError):
                return
            if state == 'Z' or time.monotonic() > deadline:
                break
            time.sleep(0.02)
        self.assertEqual(state, 'Z', 'selector child is still running')

    def test_opted_out_dialogue_is_not_captured_after_reenabling(self):
        marker = self.home / '.cairn-no-memory'
        marker.touch()
        private = [dict(role='user', content='Do not remember this turn.')]
        with patch.object(self.provider, 'invoke') as invoke:
            self.provider.sync_turn('Do not remember this turn.', '', session_id=self.provider.session_id, messages=private)
            self.provider.on_pre_compress(private)
            marker.unlink()
            self.provider.on_session_end(private)
            invoke.assert_not_called()
        self.assertEqual(self.provider.last_dialogue, [])

    def test_capture_is_synchronous_and_compaction_exit_coalesces(self):
        events = []
        with patch.object(self.provider, 'invoke', side_effect=lambda event, **_: events.append(event) or {}):
            self.provider.sync_turn('', 'Selected guidance', session_id=self.provider.session_id,
                                    messages=[dict(role='assistant', content='Selected guidance')])
            self.assertEqual(events, ['SessionEnd'])
            self.provider.on_pre_compress([])
            self.provider.on_session_end([])
            self.assertEqual(events, ['SessionEnd', 'PreCompact', 'SessionStart'])

    def test_shutdown_is_idempotent_and_session_switch_keeps_identity(self):
        self.provider.context = 'old context'
        self.provider.on_session_switch('new/slack:thread')
        with patch.object(self.provider, 'invoke', return_value={}):
            self.provider.on_turn_start(1, 'Check status')
        self.assertEqual(self.provider.session_id, 'new/slack:thread')
        self.assertEqual(self.provider.context, '')
        self.provider.shutdown()
        self.provider.shutdown()
        self.assertFalse(self.provider.enabled)

    def test_delayed_old_boundary_does_not_rebind_current_turn(self):
        current = [dict(role='user', content='Current owner correction.')]
        self.provider.on_session_switch('current')
        with patch.object(self.provider, 'invoke', return_value={}) as invoke:
            self.provider.on_turn_start(1, 'Current owner correction.')
            self.provider.last_dialogue = self.provider.selected_dialogue(current)
            self.provider.on_session_end([dict(role='user', content='Previous work.')])
            self.assertEqual(invoke.call_count, 2)
            self.provider.sync_turn('Current owner correction.', '', session_id='current', messages=current)
            self.assertEqual(self.provider.session_id, 'current')

    def test_failed_capture_is_not_silently_superseded_by_next_turn(self):
        first = [dict(role='user', content='PRIVATE selected first turn')]
        second = [dict(role='user', content='PRIVATE selected second turn')]
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=1, stdout='')):
            with self.assertLogs(provider_mod.logger, level='WARNING'):
                self.provider.sync_turn('PRIVATE selected first turn', '', session_id=self.provider.session_id, messages=first)
        record = controls_mod.read_control(self.home, self.provider.control_key)
        self.assertTrue(record['pending'])
        self.assertEqual(record['pending_digest'], controls_mod.dialogue_digest(engine_mod.dialogue(first)))
        with patch.object(self.provider, 'invoke', return_value={}) as invoke:
            self.provider.on_turn_start(2, 'next question')
            self.assertEqual(invoke.call_count, 2)
            self.provider.sync_turn('next question', '', session_id=self.provider.session_id, messages=second)
        record = controls_mod.read_control(self.home, self.provider.control_key)
        self.assertEqual(record['pending_digest'], controls_mod.dialogue_digest(engine_mod.dialogue(second)))
        self.assertFalse(record['pending'])

    def test_external_discard_or_retry_prevents_double_capture_on_session_end(self):
        first = [dict(role='user', content='PRIVATE selected first turn')]
        with patch.object(provider_mod, 'run_engine', return_value=types.SimpleNamespace(returncode=1, stdout='')):
            with self.assertLogs(provider_mod.logger, level='WARNING'):
                self.provider.sync_turn('PRIVATE selected first turn', '', session_id=self.provider.session_id, messages=first)
        self.assertTrue(self.provider.capture_pending)
        # Simulate /cairn discard updating the control record externally.
        with controls_mod.change_control(self.home, self.provider.control_key) as record:
            record.update(pending=False, last_capture=dict(outcome='discarded'))
        with patch.object(self.provider, 'invoke') as invoke:
            self.provider.on_session_end(first)
            invoke.assert_not_called()
        self.assertFalse(self.provider.capture_pending)

    def test_cli_process_identity_does_not_reuse_pid_controls(self):
        controls = load_module('hermes_controls_identity_test', CAIRN_PKG / 'controls.py')
        boot = '11111111-1111-1111-1111-111111111111'

        def identity(start, boot_id=boot):
            status = '42 (worker with ) name) ' + ' '.join(['S'] + ['0'] * 18 + [str(start)])
            with patch.object(controls.os, 'getpid', return_value=42), patch.object(
                    controls.Path, 'read_text', side_effect=[status, boot_id]):
                return controls.conversation_key('cli')

        first = identity(100)
        self.assertEqual(first, identity(100))
        self.assertNotEqual(first, identity(101))
        self.assertNotEqual(first, identity(100, '22222222-2222-2222-2222-222222222222'))
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            controls.set_context(home, first, [tmp, 'Old process'])
            self.assertEqual(controls.read_control(home, identity(101)), {})
            self.assertEqual(controls.read_control(home, 'cli/42'), {})

    def test_binding_survives_reload_isolates_threads_and_refuses_pending_change(self):
        controls = load_module('hermes_controls_test', CAIRN_PKG / 'controls.py')
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            a = controls.conversation_key('slack', 'team/channel/thread-a')
            b = controls.conversation_key('slack', 'team/channel/thread-b')
            self.assertIn('Migration', controls.set_context(home, a, [tmp, 'Migration']))
            self.assertEqual(controls.read_control(home, a)['binding']['workstream'], 'Migration')
            self.assertEqual(controls.read_control(home, b), {})
            with controls.change_control(home, a) as state:
                state['pending'] = True
            self.assertIn('unconfirmed', controls.set_context(home, a, ['clear']))
            self.assertEqual(controls.read_control(home, a)['binding']['workstream'], 'Migration')
            with controls.change_control(home, a) as state:
                state['pending'] = False
            controls.set_context(home, a, ['clear'])
            self.assertIsNone(controls.read_control(home, a)['binding'])

    def test_explicit_context_captures_current_turn_without_prior_project_dialogue(self):
        provider = provider_mod.CairnProvider()
        provider.turn_capture = True
        messages = [
            dict(role='user', content='Old project secret topic'),
            dict(role='assistant', content='Old answer'),
            dict(role='user', content='Current migration'),
            dict(role='assistant', content='Tests remain'),
        ]
        self.assertEqual(
            provider.selected_dialogue(messages),
            [dict(role='user', text='Current migration'), dict(role='assistant', text='Tests remain')],
        )


class HermesInstalledLimits(unittest.TestCase):
    """An installed memory package waits for each call as long as its
    installation.json says: the hook's own limit for the event it is sent."""

    def test_installed_calls_take_the_written_limits(self):
        provider = provider_mod.CairnProvider()
        argv = ['sh', '-c', 'exec "$@"', 'cairn-hook', '/opt/cairn-lifecycle', 'hook', '--installation', 'hermes-1', '--event']
        provider.config = dict(
            id='hermes-1',
            commands={'UserPromptSubmit': argv + ['UserPromptSubmit'], 'SessionEnd': argv + ['PreCompact']},
            timeouts={'UserPromptSubmit': 21, 'SessionEnd': 151},
        )
        self.assertEqual(provider.engine_command('UserPromptSubmit')[1], 21)
        self.assertEqual(provider.engine_command('SessionEnd'), (argv + ['PreCompact'], 151))
        for limits in (None, {}, {'UserPromptSubmit': '21'}, {'UserPromptSubmit': True}, {'UserPromptSubmit': 0}):
            provider.config['timeouts'] = limits
            with self.assertRaises(ValueError):
                provider.engine_command('UserPromptSubmit')
        provider.config = dict(commands={'UserPromptSubmit': ['cairn-lifecycle', 'memory']})
        self.assertEqual(provider.engine_command('UserPromptSubmit')[1], engine_mod.SELECTED_TIMEOUTS['UserPromptSubmit'])


if __name__ == '__main__':
    unittest.main()
