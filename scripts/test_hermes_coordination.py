"""Selected provider observations and socket bridge lifetime across Hermes callbacks."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import types
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
HERMES_COMMANDS = {
    ev: ['cairn-lifecycle', 'coordination', 'hook', '--config', 'config']
    for ev in ('TurnStart', 'TurnEnd', 'ProviderObservation', 'SessionEnd')
}


class HermesInstalledGatewayWake(unittest.TestCase):
    @unittest.skipUnless(os.environ.get('CAIRN_HERMES_PYTHON') and os.environ.get('CAIRN_HERMES_ROOT'),
                         'set CAIRN_HERMES_PYTHON and CAIRN_HERMES_ROOT for the native gateway')
    def test_disposable_telegram_and_signal_gateway(self):
        subprocess.run([os.environ['CAIRN_HERMES_PYTHON'], '-B', str(ROOT / 'scripts/check_hermes_gateway_wake.py')],
                       env={**os.environ, 'PYTHONPATH': os.environ['CAIRN_HERMES_ROOT']},
                       check=True, timeout=60)


class HermesProviderObservation(unittest.TestCase):
    def test_only_owner_provider_failure_and_recovery_are_retained(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            (home / 'cairn-coordination.json').write_text(json.dumps(dict(commands=HERMES_COMMANDS, config='config')))
            modules = {
                'hermes_constants': types.SimpleNamespace(get_hermes_home=lambda: home),
                'tools.terminal_tool': types.SimpleNamespace(get_session_cwd=lambda _: directory, resolve_task_overrides=lambda _: {}),
            }
            spec = importlib.util.spec_from_file_location('hermes_coordination_test', ROOT / 'integrations/hermes/coordination.py')
            plugin = importlib.util.module_from_spec(spec)
            with patch.dict(sys.modules, modules):
                spec.loader.exec_module(plugin)
            callbacks = {}
            unload = []
            cli = types.SimpleNamespace(session_id='owner', _active_turn_id='owner:turn',
                                        _admission_lock=threading.RLock())
            ctx = types.SimpleNamespace(
                _manager=types.SimpleNamespace(_cli_ref=cli),
                register_hook=lambda name, callback: callbacks.update({name: callback}),
                register_middleware=lambda name, callback: None,
                on_unload=unload.append,
            )
            plugin.register(ctx)
            sent = []

            def run(*_, **kwargs):
                sent.append(json.loads(kwargs['input']))
                return types.SimpleNamespace(returncode=0, stdout=json.dumps({'cairn': {'documentarian_member': True}}))

            with patch.object(plugin.subprocess, 'run', side_effect=run), patch.dict(os.environ, CAIRN_WAKE_CONTEXT='wake.json'):
                try:
                    callbacks['pre_llm_call'](session_id='owner', turn_id='owner:turn', platform='cli')
                    self.assertNotIn('source', sent[-1])
                    callbacks['pre_llm_call'](session_id='owner', turn_id='owner:turn', platform='cli',
                                              conversation_history=[{'_compressed_summary': True, 'content': 'PRIVATE'}])
                    self.assertEqual(sent[-1]['source'], 'compact')
                    self.assertEqual(len(sent[-1]['compaction_marker']), 64)
                    callbacks['pre_llm_call'](session_id='child', parent_session_id='owner')
                    callbacks['api_request_error'](session_id='child', status_code=429, reason='rate_limit')
                    self.assertEqual(len(sent), 2)
                    callbacks['api_request_error'](session_id='owner', status_code=429, reason='rate_limit',
                                                   error={'message': 'PRIVATE'}, request={'body': 'PRIVATE'})
                    self.assertEqual(sent[-1]['provider_failure'],
                                     dict(harness='hermes', source='native-hook', kind='rate_limit', code='rate_limit', status=429))
                    callbacks['post_api_request'](session_id='owner', response={'text': 'PRIVATE'})
                    self.assertIsNone(sent[-1]['provider_failure'])
                    callbacks['api_request_error'](session_id='owner', status_code=402, reason='billing')
                    self.assertEqual(sent[-1]['provider_failure']['kind'], 'billing')
                    callbacks['api_request_error'](session_id='owner', status_code=500, reason='server_error')
                    self.assertIsNone(sent[-1]['provider_failure'])
                    self.assertNotIn('PRIVATE', json.dumps(sent))
                    callbacks['post_llm_call'](session_id='owner', turn_id='owner:turn', platform='cli')
                finally:
                    for close in unload:
                        close()


class HermesInstalledCoordination(unittest.TestCase):
    """The installed coordination package sends its native events and waits
    for each as long as its installation.json says."""

    def test_native_events_take_the_written_limits(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            package = home / 'plugins' / 'cairn-coordination'
            package.mkdir(parents=True)
            (package / '__init__.py').write_text((ROOT / 'integrations/hermes/coordination.py').read_text())
            argv = ['sh', '-c', 'exec "$@"', 'cairn-hook', '/opt/cairn-lifecycle', 'hook', '--installation', 'hermes-1', '--event']
            events = ('TurnStart', 'TurnEnd', 'ProviderObservation', 'SessionEnd')
            limits = dict(TurnStart=21, TurnEnd=7, ProviderObservation=22, SessionEnd=8)
            (package / 'installation.json').write_text(json.dumps(dict(
                id='hermes-1', version='1.0.0', commands={ev: argv + [ev] for ev in events}, timeouts=limits)))
            modules = {
                'hermes_constants': types.SimpleNamespace(get_hermes_home=lambda: home),
                'tools.terminal_tool': types.SimpleNamespace(get_session_cwd=lambda _: directory, resolve_task_overrides=lambda _: {}),
            }
            spec = importlib.util.spec_from_file_location('hermes_installed_coordination_test', package / '__init__.py')
            plugin = importlib.util.module_from_spec(spec)
            with patch.dict(sys.modules, modules):
                spec.loader.exec_module(plugin)
            callbacks, unload = {}, []
            cli = types.SimpleNamespace(session_id='owner', _active_turn_id='', _admission_lock=threading.RLock())
            ctx = types.SimpleNamespace(
                _manager=types.SimpleNamespace(_cli_ref=cli),
                register_hook=lambda name, callback: callbacks.update({name: callback}),
                register_middleware=lambda name, callback: None,
                on_unload=unload.append,
            )
            plugin.register(ctx)
            sent = []

            def run(argv, **kwargs):
                sent.append((argv[-1], json.loads(kwargs['input'])['hook_event_name'], kwargs['timeout']))
                return types.SimpleNamespace(returncode=0, stdout='{}')

            with patch.object(plugin.subprocess, 'run', side_effect=run), patch.dict(os.environ, CAIRN_WAKE_CONTEXT='wake.json'):
                try:
                    callbacks['pre_llm_call'](session_id='owner', turn_id='owner:turn', platform='cli', user_message='hi')
                    callbacks['api_request_error'](session_id='owner', status_code=429, reason='rate_limit')
                    callbacks['post_llm_call'](session_id='owner', turn_id='owner:turn', platform='cli')
                    # A gateway turn ends its session.
                    callbacks['pre_llm_call'](session_id='gateway', turn_id='gateway:turn', platform='slack', user_message='hi')
                    callbacks['post_llm_call'](session_id='gateway', turn_id='gateway:turn', platform='slack')
                finally:
                    for close in unload:
                        close()
            self.assertEqual(sent, [('TurnStart', 'TurnStart', 21), ('ProviderObservation', 'ProviderObservation', 22),
                                    ('TurnEnd', 'TurnEnd', 7), ('TurnStart', 'TurnStart', 21),
                                    ('SessionEnd', 'SessionEnd', 8), ('SessionEnd', 'SessionEnd', 8)])


BRIDGE_CHILD = r'''
import importlib.util, json, os, socket, sys, threading, time, types
from pathlib import Path
home = Path(sys.argv[1]); root = Path(sys.argv[2]); mode = sys.argv[3]
sys.modules['hermes_constants'] = types.SimpleNamespace(get_hermes_home=lambda: home)
sys.modules['tools.terminal_tool'] = types.SimpleNamespace(get_session_cwd=lambda _: str(home), resolve_task_overrides=lambda _: {})
spec = importlib.util.spec_from_file_location('hermes_bridge_child', root/'integrations/hermes/coordination.py')
plugin = importlib.util.module_from_spec(spec); spec.loader.exec_module(plugin)
unload = []
cli = types.SimpleNamespace(session_id='owner', _active_turn_id='', _admission_lock=threading.RLock())
ctx = types.SimpleNamespace(_manager=types.SimpleNamespace(_cli_ref=cli), register_hook=lambda *a: None,
                            register_middleware=lambda *a: None, on_unload=unload.append)
path = f'/tmp/cairn-hermes-{os.getpid()}.sock'
holders = []
if mode == 'saturated':
    live = socket.socket(socket.AF_UNIX); live.bind(path); live.listen(1); holders.append(live)
    for _ in range(4):
        queued = socket.socket(socket.AF_UNIX); queued.setblocking(False)
        try:
            queued.connect(path)
        except (BlockingIOError, OSError):
            pass
        holders.append(queued)
    live_inode = os.stat(path).st_ino
elif mode == 'stale':
    dead = socket.socket(socket.AF_UNIX); dead.bind(path); dead.close()
started = time.monotonic()
plugin.register(ctx)
elapsed = time.monotonic() - started
if mode == 'saturated':
    print(json.dumps(dict(pid=os.getpid(), bound=False, elapsed=elapsed, kept_live=os.path.exists(path) and os.stat(path).st_ino == live_inode)), flush=True)
    os.unlink(path)
    raise SystemExit(0)
print(json.dumps(dict(pid=os.getpid(), bound=os.path.exists(path))), flush=True)
if mode == 'pipelined':
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(2)
        client.connect(path)
        requests = [dict(id=n, method='session/status', params=dict(session_id='owner')) for n in (1, 2)]
        client.sendall((''.join(json.dumps(request) + '\n' for request in requests)).encode('utf-8'))
        reader = client.makefile('r', encoding='utf-8')
        responses = [json.loads(reader.readline()) for _ in requests]
    print(json.dumps(dict(responses=responses)), flush=True)
    for close in unload:
        close()
elif mode == 'unload':
    for close in unload:
        close()
    print(json.dumps(dict(after_unload=os.path.exists(path))), flush=True)
elif mode == 'fork':
    child = os.fork()
    if child == 0:
        sys.exit(0)
    os.waitpid(child, 0)
    print(json.dumps(dict(after_fork_child=os.path.exists(path))), flush=True)
'''


class HermesBridgeSocketLifetime(unittest.TestCase):
    def run_child(self, mode):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            (home / 'cairn-coordination.json').write_text(json.dumps(dict(commands=HERMES_COMMANDS, config='config')))
            result = subprocess.run([sys.executable, '-c', BRIDGE_CHILD, str(home), str(ROOT), mode],
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            lines = [json.loads(line) for line in result.stdout.splitlines()]
            return lines, Path(f"/tmp/cairn-hermes-{lines[0]['pid']}.sock")

    def test_socket_is_bound_before_register_returns_and_removed_on_immediate_unload(self):
        lines, path = self.run_child('unload')
        self.assertTrue(lines[0]['bound'])
        self.assertFalse(lines[1]['after_unload'])
        self.assertFalse(path.exists())

    def test_complete_requests_in_one_write_are_drained(self):
        lines, path = self.run_child('pipelined')
        self.assertEqual([response['id'] for response in lines[1]['responses']], [1, 2])
        self.assertEqual([response['result']['session_id'] for response in lines[1]['responses']], ['owner', 'owner'])
        self.assertFalse(path.exists())

    def test_socket_is_removed_on_exit_without_unload(self):
        lines, path = self.run_child('exit')
        self.assertTrue(lines[0]['bound'])
        self.assertFalse(path.exists())

    def test_wedged_live_bridge_does_not_block_register_or_lose_its_socket(self):
        lines, path = self.run_child('saturated')
        self.assertLess(lines[0]['elapsed'], 3)
        self.assertTrue(lines[0]['kept_live'])

    def test_stale_socket_file_is_replaced(self):
        lines, path = self.run_child('stale')
        self.assertTrue(lines[0]['bound'])
        self.assertFalse(path.exists())

    def test_forked_child_exit_keeps_the_parent_socket(self):
        lines, path = self.run_child('fork')
        self.assertTrue(lines[1]['after_fork_child'])
        self.assertFalse(path.exists())


if __name__ == '__main__':
    unittest.main()
