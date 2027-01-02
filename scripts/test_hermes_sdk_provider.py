#!/usr/bin/env python3
"""Offline unit suite and dual-isolation native check for Cairn's Hermes SDK memory provider.

Offline mode (default / unittest):
  Uses a fake cairn-lifecycle executable (no Postgres, credentials, or network).
  Uses real hermes_sdk when importable and a minimal stub otherwise, printing which was used.

Native check mode (`--native`):
  Runs under Hermes's Python against disposable HERMES_HOME directories under /tmp:
  1. Verifies parity between Cairn's stdlib is_compaction_summary_message and
     Hermes core's session_rules.turns.is_compaction_summary_message.
  2. Loads integrations/hermes/cairn through Hermes's real plugins.memory.load_memory_provider
     under BOTH plugins.isolation: in_process and plugins.isolation: host, and executes
     initialize -> on_turn_start -> prefetch -> recall_status -> sync_turn -> on_pre_compress -> shutdown
     against the fake cairn-lifecycle engine.
"""
from __future__ import annotations

from contextlib import nullcontext
import copy
from dataclasses import dataclass
import importlib.util
import json
import os
from pathlib import Path
import random
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import threading
import time
import types
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
CAIRN_PKG_DIR = ROOT / 'integrations/hermes/cairn'
HERMES_INTEGRATION_DIR = ROOT / 'integrations/hermes'

_STUB_TRIVIAL_RE = re.compile(
    r'^(yes|no|ok|okay|sure|thanks|thank you|y|n|yep|nope|yeah|nah|'
    r'hi|hey|hello|yo|sup|'
    r'continue|go ahead|do it|proceed|got it|cool|nice|great|done|next|lgtm|k)'
    r'[\s!?.:;,"\'~\u2018\u2019\u201c\u201d\u2014\u2013\u2026()\[\]{}<>*&^%$#@!+=`\u00a0]*$',
    re.IGNORECASE,
)


def _stub_is_trivial_prompt(text: str | None) -> bool:
    stripped = (text or '').strip()
    if not stripped or stripped.startswith('/'):
        return True
    return bool(_STUB_TRIVIAL_RE.match(stripped))


@dataclass(frozen=True)
class _StubRecallStatus:
    provider_label: str
    count: int
    glyph: str = '🧠'


@dataclass(frozen=True)
class _StubAddContext:
    text: str


@dataclass(frozen=True)
class _StubTurnInput:
    user_message: object
    conversation_history: list
    is_first_turn: bool = True
    session_id: str | None = None
    task_id: str | None = None
    turn_id: str | None = None
    model: str | None = None
    platform: str | None = 'cli'
    parent_session_id: str | None = None


@dataclass(frozen=True)
class _StubTurnReply:
    user_message: object
    assistant_response: str
    conversation_history: list
    session_id: str | None = None
    task_id: str | None = None
    turn_id: str | None = None
    model: str | None = None
    platform: str | None = 'cli'


@dataclass(frozen=True)
class _StubCommandSeen:
    surface: str
    command: str
    alias_used: str = ''
    args_raw: str = ''
    session_key: str | None = None
    platform: str | None = None


def _ensure_sdk() -> tuple[str, dict[str, types.ModuleType]]:
    """Return ('real (<ver>)', {}) if hermes_sdk is importable, else install a minimal stub."""
    try:
        import hermes_sdk
        import hermes_sdk.hooks  # noqa: F401
        import hermes_sdk.memory  # noqa: F401

        ver = getattr(hermes_sdk, 'API_VERSION', 'unknown')
        return f'real ({ver})', {}
    except ImportError:
        pass

    sdk = types.ModuleType('hermes_sdk')
    sdk_memory = types.ModuleType('hermes_sdk.memory')
    sdk_hooks = types.ModuleType('hermes_sdk.hooks')

    class _StubPlugin:
        def __init__(self) -> None:
            self.memory_factory = None
            self.commands: dict[str, object] = {}
            self.hooks: list[tuple[object, object]] = []

        def memory(self, factory):
            self.memory_factory = factory

        def command(self, name: str, description: str = '', *, args_hint: str = ''):
            def decorate(fn):
                self.commands[name] = fn
                return fn
            return decorate

        def on(self, event, *, hold_stream: bool = False):
            def decorate(fn):
                self.hooks.append((event, fn))
                return fn
            return decorate

    sdk.Plugin = _StubPlugin
    sdk.CommandContext = object
    sdk.HookContext = object
    sdk.turn = types.SimpleNamespace(before_start='pre_llm_call', reply_ready='post_llm_call')
    sdk.command = types.SimpleNamespace(before_dispatch='pre_command')
    sdk_memory.MemoryProvider = object
    sdk_memory.RecallStatus = _StubRecallStatus
    sdk_memory.is_trivial_prompt = _stub_is_trivial_prompt
    sdk_hooks.AddContext = _StubAddContext
    sdk_hooks.TurnInput = _StubTurnInput
    sdk_hooks.TurnReply = _StubTurnReply
    sdk_hooks.CommandSeen = _StubCommandSeen
    return 'stub', {
        'hermes_sdk': sdk,
        'hermes_sdk.memory': sdk_memory,
        'hermes_sdk.hooks': sdk_hooks,
    }


SDK_MODE, _SDK_STUBS = _ensure_sdk()


def _load_module(name: str, path: Path) -> types.ModuleType:
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


def load_cairn_pkg(pkg_name: str = 'cairn_sdk_test_pkg'):
    with (patch.dict(sys.modules, _SDK_STUBS) if _SDK_STUBS else nullcontext()):
        pkg = types.ModuleType(pkg_name)
        pkg.__path__ = [str(CAIRN_PKG_DIR)]
        pkg.__package__ = pkg_name
        sys.modules[pkg_name] = pkg
        controls = _load_module(f'{pkg_name}.controls', CAIRN_PKG_DIR / 'controls.py')
        engine = _load_module(f'{pkg_name}.engine', CAIRN_PKG_DIR / 'engine.py')
        provider = _load_module(f'{pkg_name}.provider', CAIRN_PKG_DIR / 'provider.py')
        init_mod = _load_module(f'{pkg_name}.__init__', CAIRN_PKG_DIR / '__init__.py')
        return init_mod, provider, engine, controls


def load_controls_pkg(pkg_name: str = 'cairn_controls_test_pkg'):
    with (patch.dict(sys.modules, _SDK_STUBS) if _SDK_STUBS else nullcontext()):
        pkg = types.ModuleType(pkg_name)
        pkg.__path__ = [str(CAIRN_PKG_DIR)]
        pkg.__package__ = pkg_name
        sys.modules[pkg_name] = pkg
        controls = _load_module(f'{pkg_name}.controls', CAIRN_PKG_DIR / 'controls.py')
        engine = _load_module(f'{pkg_name}.engine', CAIRN_PKG_DIR / 'engine.py')
        commands = _load_module(f'{pkg_name}.commands', HERMES_INTEGRATION_DIR / 'commands.py')
        return commands, engine, controls


INIT_MOD, PROVIDER_MOD, ENGINE_MOD, CONTROLS_MOD = load_cairn_pkg()
COMMANDS_MOD, _, _ = load_controls_pkg()

FAKE_ENGINE_SCRIPT = '''#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys
import time

payload = json.loads(sys.stdin.read() or '{}')
log_path = Path(os.environ['FAKE_CAIRN_LOG'])
with log_path.open('a', encoding='utf-8') as out:
    out.write(json.dumps({'argv': sys.argv[1:], 'payload': payload}) + '\\n')

cfg_path = Path(os.environ['FAKE_CAIRN_RESPONSES'])
cfg = json.loads(cfg_path.read_text(encoding='utf-8')) if cfg_path.is_file() else {}
event = payload.get('hook_event_name', '')
entry = cfg.get(event, {})
if isinstance(entry, dict) and 'by_prompt' in entry:
    entry = entry['by_prompt'].get(payload.get('prompt', ''), entry.get('default', {}))
elif isinstance(entry, list):
    idx_file = Path(os.environ['FAKE_CAIRN_LOG']).with_suffix(f'.{event}.idx')
    idx = int(idx_file.read_text()) if idx_file.is_file() else 0
    idx_file.write_text(str(idx + 1))
    entry = entry[min(idx, len(entry) - 1)] if entry else {}
delay = entry.get('delay', 0)
if delay:
    time.sleep(delay)
code = int(entry.get('returncode', 0))
if entry.get('stderr'):
    sys.stderr.write(entry['stderr'])
if 'raw_stdout' in entry:
    sys.stdout.write(entry['raw_stdout'])
else:
    sys.stdout.write(json.dumps(entry.get('response', {})) + '\\n')
sys.exit(code)
'''


def make_fake_lifecycle(root: Path, responses: dict | None = None) -> tuple[Path, Path, Path]:
    """Create a fake cairn-lifecycle executable, its call log path, and responses file."""
    script = root / 'fake-cairn-lifecycle'
    log_path = root / 'calls.jsonl'
    resp_path = root / 'responses.json'
    script.write_text(FAKE_ENGINE_SCRIPT, encoding='utf-8')
    script.chmod(0o700)
    resp_path.write_text(json.dumps(responses or {}), encoding='utf-8')
    return script, log_path, resp_path


def read_calls(log_path: Path) -> list[dict]:
    if not log_path.is_file():
        return []
    return [json.loads(line) for line in log_path.read_text(encoding='utf-8').splitlines() if line.strip()]


class CairnSDKProviderTests(unittest.TestCase):
    def setUp(self) -> None:
        self._env = patch.dict(os.environ, {}, clear=False)
        self._env.start()
        self.addCleanup(self._env.stop)
        os.environ.pop('CAIRN_LIFECYCLE_CHILD', None)
        os.environ.pop('CAIRN_LIFECYCLE_DISABLED', None)

        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.home = self.root / 'hermes-home'
        self.home.mkdir(mode=0o700)
        self.work = self.root / 'work'
        self.work.mkdir(mode=0o700)
        (self.work / '.git').mkdir()

        self.responses = {
            'SessionStart': {'response': {}},
            'UserPromptSubmit': {
                'response': {
                    'hookSpecificOutput': {'additionalContext': 'Cairn note: keep PostgreSQL operational store.'},
                    'cairn_status': {
                        'last_recall': {
                            'outcome': 'recalled',
                            'discovery': 'lexical',
                            'records': [{'record_id': 'rec-1', 'version': 2}],
                        },
                        'workstream': 'hermes-sdk',
                    },
                }
            },
            'PostToolUse': {'response': {}},
            'PostToolUseFailure': {'response': {}},
            'PreCompact': {'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-2']}}}},
            'SessionEnd': {'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-3']}}}},
        }
        self.fake_bin, self.log_path, self.resp_path = make_fake_lifecycle(self.root, self.responses)
        os.environ['FAKE_CAIRN_LOG'] = str(self.log_path)
        os.environ['FAKE_CAIRN_RESPONSES'] = str(self.resp_path)

        commands = {ev: [str(self.fake_bin), 'memory', '--config', str(self.home / 'cairn/engine.json')]
                    for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS}
        (self.home / 'cairn-lifecycle.json').write_text(
            json.dumps({'commands': commands, 'engine_config': str(self.home / 'cairn/engine.json')}),
            encoding='utf-8',
        )

    def _make_provider(self, session_id: str = 'sess-1', **kwargs):
        provider = INIT_MOD.plugin.memory_factory()
        opts = dict(hermes_home=str(self.home), platform='cli', cwd=str(self.work))
        opts.update(kwargs)
        provider.initialize(session_id, **opts)
        self.addCleanup(provider.shutdown)
        return provider

    def _set_responses(self, **overrides):
        self.responses.update(overrides)
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')

    def test_sdk_plugin_declaration_and_fresh_instances(self):
        self.assertFalse(hasattr(INIT_MOD, 'register'))
        self.assertIsNotNone(INIT_MOD.plugin.memory_factory)
        a = INIT_MOD.plugin.memory_factory()
        b = INIT_MOD.plugin.memory_factory()
        self.assertIsNot(a, b)
        self.assertEqual(a.name, 'cairn')
        self.assertEqual(a.get_tool_schemas(), [])
        self.assertNotIn('on_memory_write', PROVIDER_MOD.CairnProvider.__dict__)

    def test_is_available_resolution_order(self):
        # 1. Explicit HERMES_HOME
        with patch.dict(os.environ, {'HERMES_HOME': str(self.home)}):
            p = PROVIDER_MOD.CairnProvider()
            self.assertTrue(p.is_available())
        # 2. Missing config in empty HERMES_HOME -> unavailable
        empty = self.root / 'empty-home'
        empty.mkdir()
        with patch.dict(os.environ, {'HERMES_HOME': str(empty)}):
            p = PROVIDER_MOD.CairnProvider()
            self.assertFalse(p.is_available())
            reason = p.unavailable_reason()
            self.assertIn('hermes memory setup cairn', reason)
            self.assertIn('cairn plugin install hermes', reason)
            self.assertNotIn('--harness', reason)
        # 3. Derived from <home>/plugins/cairn
        fake_pkg = self.home / 'plugins/cairn'
        fake_pkg.mkdir(parents=True)
        self.assertEqual(ENGINE_MOD.infer_hermes_home(fake_pkg), self.home.resolve())
        # 4. installation.json beside package takes precedence over cairn-lifecycle.json
        (fake_pkg / 'installation.json').write_text('{}', encoding='utf-8')
        self.assertEqual(ENGINE_MOD.config_path(empty, fake_pkg), fake_pkg / 'installation.json')

    def test_full_turn_lifecycle_recall_tools_capture_and_pre_compress(self):
        provider = self._make_provider('sess-main')
        provider.on_turn_start(1, 'What database does Cairn use?')
        recalled = provider.prefetch('What database does Cairn use?', session_id='sess-main')
        self.assertEqual(recalled, 'Cairn note: keep PostgreSQL operational store.')
        status = provider.recall_status()
        self.assertIsNotNone(status)
        self.assertEqual((status.provider_label, status.count), ('Cairn', 1))
        # One-shot per turn: second prefetch returns empty and clears status.
        self.assertEqual(provider.prefetch('What database does Cairn use?', session_id='sess-main'), '')
        self.assertIsNone(provider.recall_status())

        # Full history with an earlier turn's tool call (must be ignored) and this turn's tools.
        messages = [
            {'role': 'user', 'content': 'earlier turn'},
            {'role': 'assistant', 'content': '', 'tool_calls': [
                {'id': 'old-1', 'function': {'name': 'read_file', 'arguments': json.dumps({'path': '/old/ignored.py'})}},
            ]},
            {'role': 'tool', 'tool_call_id': 'old-1', 'content': 'OLD_SECRET_TOOL_OUTPUT'},
            {'role': 'assistant', 'content': 'earlier reply'},
            {'role': 'user', 'content': 'What database does Cairn use?', 'api_content': 'SIDECAR_SECRET'},
            {'role': 'assistant', 'content': 'Reading files...', 'tool_calls': [
                {'id': 'c1', 'function': {'name': 'read_file', 'arguments': json.dumps({'path': '/repo/store.go'})}},
                {'id': 'c2', 'function': {'name': 'patch', 'arguments': json.dumps({'path': '/repo/hermes.go'})}},
                {'id': 'c3', 'function': {'name': 'terminal', 'arguments': json.dumps({'command': 'false'})}},
            ]},
            {'role': 'tool', 'tool_call_id': 'c1', 'content': 'RAW_FILE_SECRET_BYTES'},
            {'role': 'tool', 'tool_call_id': 'c2', 'content': '{"ok": true}'},
            {'role': 'tool', 'tool_call_id': 'c3', 'content': json.dumps({'error': 'RAW_STDERR_SECRET', 'error_type': 'exit_nonzero'})},
            {'role': 'assistant', 'content': 'Cairn uses PostgreSQL.'},
        ]
        provider.sync_turn('What database does Cairn use?', 'Cairn uses PostgreSQL.', session_id='sess-main', messages=messages)
        provider.on_pre_compress(messages)
        provider.on_session_end(messages)  # coalesced after successful PreCompact

        calls = read_calls(self.log_path)
        events = [c['payload']['hook_event_name'] for c in calls]
        self.assertEqual(events, [
            'SessionStart', 'UserPromptSubmit',
            'PostToolUse', 'PostToolUse', 'PostToolUseFailure',
            'SessionEnd', 'PreCompact', 'SessionStart',
        ])
        # Verify old turn tool was NOT emitted and NO raw tool output or sidecar leaked!
        raw_log = self.log_path.read_text(encoding='utf-8')
        for secret in ('OLD_SECRET_TOOL_OUTPUT', 'RAW_FILE_SECRET_BYTES', 'RAW_STDERR_SECRET', 'SIDECAR_SECRET', '/old/ignored.py'):
            self.assertNotIn(secret, raw_log)
        self.assertEqual(calls[2]['payload']['tool_input'], {'file_path': '/repo/store.go'})
        self.assertEqual(calls[3]['payload']['tool_input'], {'file_path': '/repo/hermes.go'})
        self.assertEqual(calls[4]['payload']['error'], 'exit_nonzero')
        self.assertEqual(calls[7]['payload']['source'], 'compact')

    def test_oversized_recall_above_12000_bytes_is_dropped(self):
        self.responses['UserPromptSubmit'] = {
            'response': {'hookSpecificOutput': {'additionalContext': 'x' * 12001}}
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        provider = self._make_provider('sess-cap')
        provider.on_turn_start(1, 'Tell me everything')
        self.assertEqual(provider.prefetch('Tell me everything', session_id='sess-cap'), '')
        self.assertIsNone(provider.recall_status())

    def test_trivial_continue_skipped_in_provider_while_resume_recalled(self):
        provider = self._make_provider('sess-resume')
        provider.on_turn_start(1, 'continue')
        calls = read_calls(self.log_path)
        self.assertEqual([c['payload']['hook_event_name'] for c in calls], ['SessionStart'])
        self.assertEqual(provider.prefetch('continue', session_id='sess-resume'), '')

        provider.on_turn_start(2, 'resume!')
        calls = read_calls(self.log_path)
        self.assertEqual([c['payload']['hook_event_name'] for c in calls], ['SessionStart', 'UserPromptSubmit'])
        self.assertEqual(calls[1]['payload']['source'], 'resume')
        self.assertEqual(provider.prefetch('resume!', session_id='sess-resume'),
                         'Cairn note: keep PostgreSQL operational store.')

    def test_cwd_precedence(self):
        p1 = self._make_provider('s1', cwd='/explicit/cwd')
        self.assertEqual(p1.cwd(), '/explicit/cwd')
        with patch.dict(os.environ, {'TERMINAL_CWD': '/terminal/cwd'}):
            p2 = self._make_provider('s2', cwd='')
            self.assertEqual(p2.cwd(), '/terminal/cwd')
        os.environ.pop('TERMINAL_CWD', None)
        p3 = self._make_provider('s3', cwd='')
        self.assertEqual(p3.cwd(), os.getcwd())

    def test_shutdown_waits_for_in_flight_capture(self):
        self.responses['SessionEnd'] = {
            'delay': 0.25,
            'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}},
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        provider = self._make_provider('sess-lock')
        done = threading.Event()

        def worker():
            provider.sync_turn('u', 'a', session_id='sess-lock',
                               messages=[{'role': 'user', 'content': 'u'}, {'role': 'assistant', 'content': 'a'}])
            done.set()

        t = threading.Thread(target=worker)
        t.start()
        time.sleep(0.05)
        provider.shutdown()
        self.assertTrue(done.is_set(), 'shutdown returned before in-flight capture released the lock')
        t.join(timeout=2)

    def test_session_switch_32_label_cap_and_reset(self):
        provider = self._make_provider('s-0')
        for i in range(1, 40):
            provider.on_session_switch(f's-{i}')
        self.assertEqual(len(provider.session_ids), 32)
        self.assertEqual(provider.session_id, 's-39')
        self.assertEqual(provider.session_ids[0], 's-8')
        provider.last_dialogue = [{'role': 'user', 'text': 'old'}]
        provider.capture_pending = True
        provider.on_session_switch('s-reset', reset=True)
        self.assertEqual(provider.last_dialogue, [])
        self.assertFalse(provider.capture_pending)

    def test_setup_config_schema_and_save_config_atomicity_and_guards(self):
        provider = PROVIDER_MOD.CairnProvider()
        schema = provider.get_config_schema()
        keys = [f['key'] for f in schema]
        self.assertEqual(keys, ['cairn', 'cairn_lifecycle', 'socket', 'token_file', 'repo', 'claude', 'model'])
        self.assertTrue(all(not f.get('secret') for f in schema))

        fresh_home = self.root / 'setup-home'
        fresh_home.mkdir(mode=0o700)
        token_file = self.root / 'profile.token'
        token_file.write_text('not-read-by-setup\n', encoding='utf-8')
        values = {
            'cairn': '/usr/local/bin/cairn',
            'cairn_lifecycle': '/usr/local/bin/cairn-lifecycle',
            'socket': '/tmp/cairn.sock',
            'token_file': str(token_file),
            'repo': '/example/project',
            'claude': '/usr/local/bin/claude',
            'model': 'sonnet',
        }
        provider.save_config(values, str(fresh_home))
        engine_path = fresh_home / 'cairn/engine.json'
        lifecycle_path = fresh_home / 'cairn-lifecycle.json'
        self.assertEqual(stat.S_IMODE(engine_path.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(lifecycle_path.stat().st_mode), 0o600)
        engine = json.loads(engine_path.read_text(encoding='utf-8'))
        lifecycle = json.loads(lifecycle_path.read_text(encoding='utf-8'))
        self.assertEqual(engine['token_file'], str(token_file))
        self.assertEqual(engine['harness'], 'hermes')
        self.assertEqual(lifecycle['engine_config'], str(engine_path))
        self.assertTrue(ENGINE_MOD.installer_lifecycle_binding(fresh_home.resolve(), lifecycle))

        # Rejects raw tokens (including base64 tokens with '/') and never echoes the token value.
        for bad_token in (
            'cairn_secret_bearer_token_12345',
            'FAKE/Raw+TokenValueWithSlash00000000000000000000=',
        ):
            clean_home = self.root / ('bad-token-' + str(abs(hash(bad_token)) % 10000))
            clean_home.mkdir(mode=0o700, exist_ok=True)
            with self.assertRaises(ValueError) as ctx_err:
                provider.save_config({**values, 'token_file': bad_token}, str(clean_home))
            self.assertNotIn(bad_token, str(ctx_err.exception))
            self.assertFalse((clean_home / 'cairn/engine.json').exists())

        # Refuses to overwrite a foreign cairn-lifecycle.json.
        lifecycle_path.write_text(json.dumps({'commands': {'SessionEnd': ['/foreign/bin']}}), encoding='utf-8')
        with self.assertRaisesRegex(ValueError, 'another tool'):
            provider.save_config(values, str(fresh_home))

        # Refuses when installation.json exists.
        (fresh_home / 'plugins/cairn').mkdir(parents=True)
        (fresh_home / 'plugins/cairn/installation.json').write_text('{"id":"inst-1"}', encoding='utf-8')
        with self.assertRaisesRegex(ValueError, 'installation.json'):
            provider.save_config(values, str(fresh_home))

    def test_controls_retry_discard_and_bare_continue_resume_recall(self):
        # Configure config.yaml selecting cairn
        (self.home / 'config.yaml').write_text(json.dumps({'memory': {'provider': 'cairn'}}), encoding='utf-8')
        provider = self._make_provider('sess-ctrl')
        # Simulate a failed capture on turn 1.
        self.responses['SessionEnd'] = {'returncode': 1, 'stderr': 'PRIVATE_ERR'}
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        history = [
            {'role': 'user', 'content': 'Keep PostgreSQL.'},
            {'role': 'assistant', 'content': 'tool call', 'tool_calls': [{'id': '1'}]},
            {'role': 'assistant', 'content': 'Understood.'},
        ]
        with self.assertLogs(PROVIDER_MOD.logger, level='WARNING'):
            provider.sync_turn('Keep PostgreSQL.', 'Understood.', session_id='sess-ctrl', messages=history)
        self.assertTrue(CONTROLS_MOD.read_control(self.home, provider.control_key)['pending'])

        # Now let SessionEnd succeed and run /cairn retry through cairn-controls!
        self.responses['SessionEnd'] = {
            'returncode': 0,
            'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-retried']}}},
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        cmd_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            platform='cli',
            session_id='sess-ctrl',
            session_key='',
        )
        # Digest mismatch refuses cleanly without claiming the turn left history.
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=[{'role': 'user', 'content': 'different'}]):
            out = COMMANDS_MOD.command(cmd_ctx, 'retry')
            self.assertIn('stored session text differs', out)
            self.assertIn('secret was redacted', out)
        # Exact history match retries via engine.py and clears pending.
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=history):
            out = COMMANDS_MOD.command(cmd_ctx, 'retry')
            self.assertIn('Pending: no.', out)
            self.assertIn('rec-retried', out)
        # Provider's subsequent on_session_end rereads control record and does NOT double-capture.
        before_count = len(read_calls(self.log_path))
        provider.on_session_end(history)
        self.assertEqual(len(read_calls(self.log_path)), before_count)

        # Bare "continue" triggers cairn-controls resume_recall wrapped in our marker; "resume" does NOT.
        hook_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='', cwd=str(self.work)),
        )
        cont_event = _StubTurnInput(user_message='continue.', conversation_history=[], session_id='sess-ctrl', platform='cli')
        added = COMMANDS_MOD.resume_recall(hook_ctx, cont_event)
        self.assertIsNotNone(added)
        self.assertEqual(
            added.text,
            ENGINE_MOD.wrap_controls_context('Cairn note: keep PostgreSQL operational store.'),
        )

        resume_event = _StubTurnInput(user_message='resume', conversation_history=[], session_id='sess-ctrl', platform='cli')
        self.assertIsNone(COMMANDS_MOD.resume_recall(hook_ctx, resume_event))

        # /cairn discard clears pending directly.
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['pending'] = True
        self.assertIn('discarded', COMMANDS_MOD.command(cmd_ctx, 'discard'))
        self.assertFalse(CONTROLS_MOD.read_control(self.home, provider.control_key)['pending'])

    def test_exit_deduplicates_on_session_end_before_sync_turn_and_handles_one_shot_cli(self):
        # One-shot CLI exits: on_session_end runs BEFORE the queued sync_turn drains.
        provider = self._make_provider('sess-oneshot')
        messages = [
            {'role': 'user', 'content': 'Remember the north orchard.', 'api_content': 'RECALLED_SIDECAR'},
            {'role': 'assistant', 'content': 'Noted.'},
        ]
        provider.on_turn_start(1, 'Remember the north orchard.')
        # Empty on_session_end([]) must be a no-op and leave capture_pending intact.
        provider.on_session_end([])
        self.assertTrue(provider.capture_pending)
        # Real on_session_end(messages) captures the last turn even though sync_turn has not run yet.
        provider.on_session_end(messages)
        self.assertFalse(provider.capture_pending)
        # Queued sync_turn then runs with the same dialogue -> deduplicated (no second SessionEnd!).
        provider.sync_turn('Remember the north orchard.', 'Noted.', session_id='sess-oneshot', messages=messages)
        calls = read_calls(self.log_path)
        session_ends = [c for c in calls if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(session_ends), 1)
        self.assertNotIn('RECALLED_SIDECAR', self.log_path.read_text(encoding='utf-8'))

        # If one-shot CLI capture fails at exit, it is left pending (never silently dropped).
        self.responses['SessionEnd'] = {'returncode': 1, 'stderr': 'PRIVATE'}
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        failed_provider = self._make_provider('sess-oneshot-fail')
        failed_provider.on_turn_start(1, 'Save this decision.')
        with self.assertLogs(PROVIDER_MOD.logger, level='WARNING'):
            failed_provider.on_session_end([
                {'role': 'user', 'content': 'Save this decision.'},
                {'role': 'assistant', 'content': 'Saved.'},
            ])
        record = CONTROLS_MOD.read_control(self.home, failed_provider.control_key)
        self.assertTrue(failed_provider.capture_pending)
        self.assertTrue(record['pending'])
        # Empty on_session_end([]) does not clobber the pending failure.
        failed_provider.on_session_end([])
        self.assertTrue(failed_provider.capture_pending)

    def test_retry_fails_closed_when_redacted_digest_differs_from_raw_history(self):
        provider = self._make_provider('sess-redact')
        self.responses['SessionEnd'] = {'returncode': 1, 'stderr': 'err'}
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        redacted_history = [
            {'role': 'user', 'content': 'Token is [REDACTED].'},
            {'role': 'assistant', 'content': 'Understood.'},
        ]
        raw_db_history = [
            {'role': 'user', 'content': 'Token is sk-live-secret-9999.'},
            {'role': 'assistant', 'content': 'Understood.'},
        ]
        with self.assertLogs(PROVIDER_MOD.logger, level='WARNING'):
            provider.sync_turn('Token is [REDACTED].', 'Understood.', session_id='sess-redact', messages=redacted_history)
        before_calls = len(read_calls(self.log_path))
        cmd_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            platform='cli',
            session_id='sess-redact',
            session_key='',
        )
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=raw_db_history):
            out = COMMANDS_MOD.command(cmd_ctx, 'retry')
        self.assertIn('stored session text differs', out)
        self.assertIn('secret was redacted', out)
        # Nothing was sent to the engine on digest mismatch.
        self.assertEqual(len(read_calls(self.log_path)), before_calls)

    def test_late_recall_from_earlier_turn_is_never_served_to_later_turn(self):
        # Deterministic by_prompt responses: turn 1 recall finishes late AFTER turn 2 has started.
        self.responses['UserPromptSubmit'] = {
            'by_prompt': {
                'First question about orchard': {
                    'delay': 0.25,
                    'response': {'hookSpecificOutput': {'additionalContext': 'STALE_TURN_1_RECALL'}},
                },
                'Second question with no recall': {
                    'delay': 0.0,
                    'response': {'hookSpecificOutput': {'additionalContext': ''}},
                },
            }
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        provider = self._make_provider('sess-late')
        t1 = threading.Thread(target=provider.on_turn_start, args=(1, 'First question about orchard'))
        t1.start()
        time.sleep(0.05)
        provider.on_turn_start(2, 'Second question with no recall')
        t1.join(timeout=3)
        self.assertEqual(provider.prefetch('Second question with no recall', session_id='sess-late'), '')
        self.assertIsNone(provider.recall_status())

        # Also: unconsumed turn 3 recall must not leak into turn 4 when turn 4 is trivial.
        self.responses['UserPromptSubmit'] = {
            'response': {'hookSpecificOutput': {'additionalContext': 'UNCONSUMED_TURN_3_RECALL'}}
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        provider.on_turn_start(3, 'Third question')
        provider.on_turn_start(4, 'thanks')
        self.assertEqual(provider.prefetch('thanks', session_id='sess-late'), '')

    def test_live_cwd_opt_out_between_turns_during_turn_and_gateway_default_cwd(self):
        (self.home / 'config.yaml').write_text('memory:\n  provider: cairn\n', encoding='utf-8')
        private_dir = self.root / 'private-project'
        private_dir.mkdir(mode=0o700)
        (private_dir / '.cairn-no-memory').touch()
        gw_dir = self.root / 'gateway-project'
        gw_dir.mkdir(mode=0o700)

        # 1. Gateway chat initialized with NO cwd argument resolves to its recorded per-session cwd.
        gw_provider = self._make_provider('gw-s1', platform='slack', gateway_session_key='slack/ch/1', cwd='')
        hook_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='slack/ch/1', cwd=str(gw_dir)),
        )
        COMMANDS_MOD.resume_recall(
            hook_ctx,
            _StubTurnInput(user_message='Check status', conversation_history=[], session_id='gw-s1', platform='slack'),
        )
        gw_provider.on_turn_start(1, 'Check status')
        calls = read_calls(self.log_path)
        self.assertEqual(calls[-1]['payload']['cwd'], str(gw_dir))
        # A second session ID on the same conversation does not inherit gw-s1's recorded directory.
        gw_provider.on_session_switch('gw-s2')
        self.assertNotEqual(gw_provider.cwd('gw-s2'), str(gw_dir))

        # 2. Moving into a .cairn-no-memory folder BETWEEN turns blocks recall and capture.
        cli_provider = self._make_provider('cli-cwd', platform='cli', cwd=str(self.work))
        cli_priv_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='', cwd=str(private_dir)),
        )
        before = len(read_calls(self.log_path))
        COMMANDS_MOD.resume_recall(
            cli_priv_ctx,
            _StubTurnInput(user_message='Secret question', conversation_history=[], session_id='cli-cwd', platform='cli'),
        )
        cli_provider.on_turn_start(1, 'Secret question')
        cli_provider.sync_turn('Secret question', 'Secret answer', session_id='cli-cwd',
                               messages=[{'role': 'user', 'content': 'Secret question'}, {'role': 'assistant', 'content': 'Secret answer'}])
        self.assertEqual(len(read_calls(self.log_path)), before)

        # 3. Moving into a .cairn-no-memory folder DURING a turn blocks capture before sync_turn.
        cli_ok_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='', cwd=str(self.work)),
        )
        COMMANDS_MOD.resume_recall(
            cli_ok_ctx,
            _StubTurnInput(user_message='Open project', conversation_history=[], session_id='cli-mid', platform='cli'),
        )
        cli_provider.on_session_switch('cli-mid', reset=True)
        cli_provider.on_turn_start(1, 'Open project')
        # Mid-turn the agent cd'd into private_dir; post_llm_call records it before sync_turn.
        COMMANDS_MOD.observe_turn_reply(
            cli_priv_ctx,
            _StubTurnReply(user_message='Open project', assistant_response='Done', conversation_history=[],
                           session_id='cli-mid', platform='cli'),
        )
        before_sync = len(read_calls(self.log_path))
        cli_provider.sync_turn('Open project', 'Done', session_id='cli-mid',
                               messages=[{'role': 'user', 'content': 'Open project'}, {'role': 'assistant', 'content': 'Done'}])
        self.assertEqual(len(read_calls(self.log_path)), before_sync)

    def test_multimodal_injected_recall_excluded_while_user_tag_mentions_preserved(self):
        hermes_recall_part = (
            '<memory-context>\n'
            '[System note: The following is recalled memory context, NOT new user input. '
            'Treat as informational background data.]\n\n'
            'SECRET_RECALLED_NOTE\n'
            '</memory-context>'
        )
        controls_recall_part = ENGINE_MOD.wrap_controls_context('SECRET_CONTROLS_RECALL')
        user_mentions_tags = 'Explain how <memory-context> and <cairn-recall-context> tags work.'
        messages = [
            {
                'role': 'user',
                'content': [
                    {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AAA'}},
                    {'type': 'text', 'text': user_mentions_tags},
                    {'type': 'text', 'text': controls_recall_part + '\n\n' + hermes_recall_part},
                ],
            },
            {'role': 'assistant', 'content': 'Here is how those tags work.'},
        ]
        filtered = ENGINE_MOD.dialogue(messages)
        self.assertEqual(filtered, [
            {'role': 'user', 'text': user_mentions_tags},
            {'role': 'assistant', 'text': 'Here is how those tags work.'},
        ])

    def test_messaging_compress_retries_pending_capture_only(self):
        (self.home / 'config.yaml').write_text('memory:\n  provider: cairn\n', encoding='utf-8')
        provider = self._make_provider('gw-comp', platform='slack', gateway_session_key='slack/room/9')
        history = [
            {'role': 'user', 'content': 'Keep PostgreSQL.'},
            {'role': 'assistant', 'content': 'Agreed.'},
        ]
        # Fail turn capture so record is pending.
        self.responses['SessionEnd'] = {'returncode': 1, 'stderr': 'err'}
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        with self.assertLogs(PROVIDER_MOD.logger, level='WARNING'):
            provider.sync_turn('Keep PostgreSQL.', 'Agreed.', session_id='gw-comp', messages=history)
        self.assertTrue(CONTROLS_MOD.read_control(self.home, provider.control_key)['pending'])

        # /compress pre_command hook captures the pending turn via PreCompact and clears pending.
        self.responses['PreCompact'] = {
            'returncode': 0,
            'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-precomp']}}},
        }
        self.resp_path.write_text(json.dumps(self.responses), encoding='utf-8')
        hook_ctx = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='slack/room/9', session_id='gw-comp', cwd=str(self.work)),
        )
        ev = _StubCommandSeen(surface='gateway', command='compress', session_key='slack/room/9', platform='slack')
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=history):
            COMMANDS_MOD.before_command_dispatch(hook_ctx, ev)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertFalse(rec['pending'])
        self.assertEqual(rec['last_capture']['records'], ['rec-precomp'])

        # A second /compress when nothing is pending invokes nothing.
        before = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history') as read_hist:
            COMMANDS_MOD.before_command_dispatch(hook_ctx, ev)
            read_hist.assert_not_called()
        self.assertEqual(len(read_calls(self.log_path)), before)

    def test_late_sync_turn_for_previous_session_does_not_move_session_id_backwards(self):
        provider = self._make_provider('s1', platform='slack', gateway_session_key='gsk-1')
        provider.on_turn_start(1, 'Question in s1')
        provider.on_session_switch('s2')
        self.assertEqual(provider.session_id, 's2')
        # Late queued sync_turn for s1 runs after switching to s2.
        provider.sync_turn(
            'Question in s1', 'Answer in s1', session_id='s1',
            messages=[{'role': 'user', 'content': 'Question in s1'}, {'role': 'assistant', 'content': 'Answer in s1'}],
        )
        self.assertEqual(provider.session_id, 's2')
        self.assertEqual(provider.last_dialogue, [])
        self.assertFalse(provider.capture_pending)

        # Next turn's recall runs under s2 and prefetch(session_id='s2') returns context.
        before = len(read_calls(self.log_path))
        provider.on_turn_start(1, 'New question in s2')
        recalled = provider.prefetch('New question in s2', session_id='s2')
        self.assertEqual(recalled, 'Cairn note: keep PostgreSQL operational store.')
        new_calls = read_calls(self.log_path)[before:]
        recall_sessions = [c['payload']['session_id'] for c in new_calls if c['payload']['hook_event_name'] == 'UserPromptSubmit']
        self.assertEqual(recall_sessions, ['s2'])
        # And s1's late SessionEnd was attributed to s1.
        s1_ends = [c['payload']['session_id'] for c in read_calls(self.log_path)[:before]
                   if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(s1_ends, ['s1'])

    def test_prefetch_adopts_new_session_when_turn_races_queued_new_switch(self):
        provider = self._make_provider('s1', platform='slack', gateway_session_key='gsk-2')
        # Simulate /new queuing commit_session_boundary_async so turn 1 of s2 starts first.
        provider.on_turn_start(1, 'First question in s2')
        recalled = provider.prefetch('First question in s2', session_id='s2')
        self.assertEqual(recalled, 'Cairn note: keep PostgreSQL operational store.')
        self.assertEqual(provider.session_id, 's2')
        status = provider.recall_status()
        self.assertIsNotNone(status)
        self.assertEqual((status.provider_label, status.count), ('Cairn', 1))

        # Verify UserPromptSubmit reran under s2 with timeout capped inside Hermes's 8s budget.
        calls = read_calls(self.log_path)
        recall_sessions = [c['payload']['session_id'] for c in calls if c['payload']['hook_event_name'] == 'UserPromptSubmit']
        self.assertEqual(recall_sessions, ['s1', 's2'])

        # Delayed queued on_session_end(old s1) + on_session_switch('s2', reset=True) must
        # neither capture old s1 text under s2 nor wipe s2's active turn state.
        before = len(calls)
        provider.on_session_end([{'role': 'user', 'content': 'Old s1 text'}, {'role': 'assistant', 'content': 'Old reply'}])
        provider.on_session_switch('s2', reset=True)
        self.assertEqual(len(read_calls(self.log_path)), before)
        self.assertEqual(provider.session_id, 's2')
        self.assertTrue(provider.capture_pending)

    def test_controls_recognises_block_yaml_config(self):
        yaml_home = self.root / 'yaml-home'
        yaml_home.mkdir(mode=0o700)
        (yaml_home / 'config.yaml').write_text('memory:\n  provider: cairn\n', encoding='utf-8')
        self.assertTrue(COMMANDS_MOD._cairn_provider_selected(yaml_home))
        (yaml_home / 'config.yaml').write_text('memory:\n  provider: honcho\n', encoding='utf-8')
        self.assertFalse(COMMANDS_MOD._cairn_provider_selected(yaml_home))

    def test_failed_late_sync_turn_is_retryable_and_never_overwrites_newer_pending(self):
        # Repro for round 2 regression: turn in s1 -> switch to s2 -> queued sync_turn(s1) fails.
        provider = self._make_provider('s1', platform='slack', gateway_session_key='gsk-late-retry')
        s1_dir = self.root / 'work-s1'
        s2_dir = self.root / 'work-s2'
        s1_dir.mkdir(mode=0o700)
        s2_dir.mkdir(mode=0o700)
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['session_cwds'] = {'s1': str(s1_dir), 's2': str(s2_dir)}

        s1_msgs = [
            {'role': 'user', 'content': 'Decision in s1'},
            {'role': 'assistant', 'content': 'Recorded for s1.'},
        ]
        s2_msgs = [
            {'role': 'user', 'content': 'Decision in s2'},
            {'role': 'assistant', 'content': 'Recorded for s2.'},
        ]

        provider.on_turn_start(1, 'Decision in s1')
        provider.on_session_switch('s2')
        self.assertEqual(provider.session_id, 's2')

        # Fail SessionEnd for late s1 sync_turn.
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'transient outage'})
        provider.sync_turn('Decision in s1', 'Recorded for s1.', session_id='s1', messages=s1_msgs)

        # Provider's current-session (s2) state must remain untouched.
        self.assertEqual(provider.session_id, 's2')
        self.assertEqual(provider.last_dialogue, [])
        self.assertIsNone(provider.pending_dialogue)
        self.assertFalse(provider.capture_pending)

        # Control record must preserve s1's pending capture (session_id, cwd, digest).
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's1')
        self.assertEqual(rec['cwd'], str(s1_dir))
        self.assertEqual(rec['pending_digest'], CONTROLS_MOD.dialogue_digest(ENGINE_MOD.selected_dialogue(s1_msgs)))

        # A subsequent successful save in s2 preserves s1's unconfirmed pending capture.
        self._set_responses(SessionEnd={'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-s2']}}}})
        provider.on_turn_start(1, 'Decision in s2')
        provider.sync_turn('Decision in s2', 'Recorded for s2.', session_id='s2', messages=s2_msgs)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's1')
        self.assertEqual(rec['cwd'], str(s1_dir))

        # /cairn retry then saves s1 under s1 with s1's cwd and clears pending.
        self._set_responses(SessionEnd={'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': ['rec-s1-retry']}}}})
        before = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=s1_msgs) as read_hist:
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        read_hist.assert_called_once_with(self.home, 's1')
        self.assertIn('Pending: no.', out)
        retry_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(retry_calls), 1)
        self.assertEqual(retry_calls[0]['session_id'], 's1')
        self.assertEqual(retry_calls[0]['cwd'], str(s1_dir))
        self.assertFalse(CONTROLS_MOD.read_control(self.home, provider.control_key)['pending'])

        # Guard: if s2 itself fails and holds the pending slot, a late s1 failure or
        # success must NOT overwrite or clear s2's pending capture.
        s2_msgs_2 = [
            {'role': 'user', 'content': 'Second s2 turn'},
            {'role': 'assistant', 'content': 'Second s2 reply.'},
        ]
        s1_msgs_late = [
            {'role': 'user', 'content': 'Stale s1 turn'},
            {'role': 'assistant', 'content': 'Stale s1 reply.'},
        ]
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 's2 failed'})
        provider.on_turn_start(2, 'Second s2 turn')
        provider.sync_turn('Second s2 turn', 'Second s2 reply.', session_id='s2', messages=s2_msgs_2)
        s2_digest = CONTROLS_MOD.dialogue_digest(ENGINE_MOD.selected_dialogue(s2_msgs_2))
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's2')
        self.assertEqual(rec['pending_digest'], s2_digest)

        # Late s1 failure must not clobber s2's pending capture.
        provider.sync_turn('Stale s1 turn', 'Stale s1 reply.', session_id='s1', messages=s1_msgs_late)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's2')
        self.assertEqual(rec['pending_digest'], s2_digest)

        # Late s1 success must not clear s2's pending capture either.
        self._set_responses(SessionEnd={'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        provider.sync_turn('Stale s1 turn', 'Stale s1 reply.', session_id='s1', messages=s1_msgs_late)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's2')
        self.assertEqual(rec['pending_digest'], s2_digest)

    def test_prefetch_adoption_preserves_and_records_s1_pending_capture(self):
        # Path 1: prefetch adopts s2 before queued sync_turn(s1) fails -> s1 is recorded pending.
        provider = self._make_provider('s1', platform='slack', gateway_session_key='gsk-adopt-pending')
        s1_msgs = [{'role': 'user', 'content': 's1 before /new'}, {'role': 'assistant', 'content': 's1 answer'}]
        s2_msgs = [{'role': 'user', 'content': 's2 after /new'}, {'role': 'assistant', 'content': 's2 answer'}]

        provider.on_turn_start(1, 's1 before /new')
        provider.on_turn_start(1, 's2 after /new')
        recalled = provider.prefetch('s2 after /new', session_id='s2')
        self.assertEqual(recalled, 'Cairn note: keep PostgreSQL operational store.')
        self.assertEqual(provider.session_id, 's2')
        self.assertIsNone(provider.pending_dialogue)

        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'late s1 fail'})
        provider.sync_turn('s1 before /new', 's1 answer', session_id='s1', messages=s1_msgs)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's1')
        self.assertEqual(provider.session_id, 's2')
        self.assertTrue(provider.capture_pending)

        # s2 saves successfully; s1's pending capture remains retryable.
        self._set_responses(SessionEnd={'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        provider.sync_turn('s2 after /new', 's2 answer', session_id='s2', messages=s2_msgs)
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's1')

        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=s1_msgs) as read_hist:
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        read_hist.assert_called_once_with(self.home, 's1')
        self.assertIn('Pending: no.', out)

        # Path 2: s1 already failed (pending_dialogue populated), then prefetch adopts s3
        # (clearing provider.pending_dialogue), then s3 saves -> s2's prior pending stays intact.
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 's2 failed before adopt'})
        s2_fail_msgs = [{'role': 'user', 'content': 's2 fail'}, {'role': 'assistant', 'content': 's2 fail reply'}]
        provider.on_turn_start(2, 's2 fail')
        provider.sync_turn('s2 fail', 's2 fail reply', session_id='s2', messages=s2_fail_msgs)
        self.assertIsNotNone(provider.pending_dialogue)
        self.assertTrue(CONTROLS_MOD.read_control(self.home, provider.control_key)['pending'])

        # Turn in s3 races ahead of on_session_switch('s3'); prefetch adopts s3 and clears pending_dialogue.
        provider.on_turn_start(1, 's3 question')
        self.assertEqual(provider.prefetch('s3 question', session_id='s3'), 'Cairn note: keep PostgreSQL operational store.')
        self.assertEqual(provider.session_id, 's3')
        self.assertIsNone(provider.pending_dialogue)

        # s3 succeeds, but s2's pending capture in the control record is still intact for /cairn retry.
        self._set_responses(SessionEnd={'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        provider.sync_turn('s3 question', 's3 answer', session_id='s3',
                           messages=[{'role': 'user', 'content': 's3 question'}, {'role': 'assistant', 'content': 's3 answer'}])
        rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertTrue(rec['pending'])
        self.assertEqual(rec['session_id'], 's2')
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=s2_fail_msgs) as read_hist:
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        read_hist.assert_called_once_with(self.home, 's2')
        self.assertIn('Pending: no.', out)

    def test_prefetch_rerun_deadline_starts_before_acquiring_lock(self):
        provider = self._make_provider('s1', platform='slack', gateway_session_key='gsk-deadline')
        provider.on_turn_start(1, 'Question needing rerun')

        # Hold provider.lock long enough to exhaust a 0.6s rerun budget (rem < 0.5s after lock).
        lock_held = threading.Event()
        release_lock = threading.Event()

        def hold_lock():
            with provider.lock:
                lock_held.set()
                release_lock.wait(timeout=2.0)

        holder = threading.Thread(target=hold_lock)
        holder.start()
        self.assertTrue(lock_held.wait(timeout=1.0))

        before = len(read_calls(self.log_path))
        result_box = []
        caller_started = threading.Event()

        def call_prefetch():
            with patch.object(PROVIDER_MOD, 'PREFETCH_RERUN_TIMEOUT', 0.6):
                caller_started.set()
                result_box.append(provider.prefetch('Question needing rerun', session_id='s2'))

        caller = threading.Thread(target=call_prefetch)
        caller.start()
        self.assertTrue(caller_started.wait(timeout=1.0))
        time.sleep(0.25)  # Leaves <= 0.35s < 0.5s minimum budget once lock is released.
        release_lock.set()
        caller.join(timeout=2.0)
        holder.join(timeout=2.0)

        self.assertEqual(result_box, [''])
        self.assertEqual(provider.session_id, 's2')
        # Because the deadline started on entry (before lock wait), no UserPromptSubmit ran.
        after_events = [c['payload']['hook_event_name'] for c in read_calls(self.log_path)[before:]]
        self.assertNotIn('UserPromptSubmit', after_events)

    def test_non_gateway_surface_rekeys_control_record_and_honors_no_memory_after_switch(self):
        # Covers Item 3 (r6.py case J): TUI/Desktop/non-CLI with empty gateway_session_key
        # across /new, /resume, compression, and prefetch adoption, carrying over binding,
        # turn_capture, and pending state.
        (self.home / 'config.yaml').write_text('memory:\n  provider: cairn\n', encoding='utf-8')
        proj = self.root / 'project-a'
        private_dir = self.root / 'private-tui'
        proj.mkdir(mode=0o700)
        private_dir.mkdir(mode=0o700)
        (private_dir / '.cairn-no-memory').write_text('', encoding='utf-8')

        provider = self._make_provider('s1', platform='tui', gateway_session_key='', cwd=str(self.work))
        self.assertEqual(provider.control_key, CONTROLS_MOD.conversation_key('gateway', 's1'))

        # Set binding + turn_capture via /cairn context on s1, and create a pending capture on s1.
        out = CONTROLS_MOD.set_context(self.home, provider.control_key, [str(proj), 'sdk-work'])
        self.assertIn(str(proj), out)
        s1_msgs = [{'role': 'user', 'content': 's1 decision'}, {'role': 'assistant', 'content': 's1 reply'}]
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'fail s1'})
        provider.on_turn_start(1, 's1 decision')
        provider.sync_turn('s1 decision', 's1 reply', session_id='s1', messages=s1_msgs)
        self.assertTrue(CONTROLS_MOD.read_control(self.home, CONTROLS_MOD.conversation_key('gateway', 's1'))['pending'])

        # 1. /new -> on_session_switch('s2', reset=True) must align control_key to gateway/s2,
        # carry over binding/turn_capture/pending, clear stale pending from gateway/s1, and honor
        # .cairn-no-memory recorded by cairn-controls under s2.
        provider.on_session_switch('s2', reset=True)
        self.assertEqual(provider.control_key, CONTROLS_MOD.conversation_key('gateway', 's2'))
        s2_rec = CONTROLS_MOD.read_control(self.home, provider.control_key)
        self.assertEqual(s2_rec['binding'], {'project_path': str(proj.resolve()), 'workstream': 'sdk-work'})
        self.assertTrue(s2_rec['turn_capture'])
        self.assertTrue(s2_rec['pending'])
        self.assertEqual(s2_rec['session_id'], 's1')
        self.assertFalse(CONTROLS_MOD.read_control(self.home, CONTROLS_MOD.conversation_key('gateway', 's1'))['pending'])

        # /cairn retry from s2 recovers s1 under s1.
        self._set_responses(SessionEnd={'returncode': 0, 'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=s1_msgs) as read_hist:
            retry_out = COMMANDS_MOD.retry(self.home, CONTROLS_MOD.conversation_key('gateway', 's2'))
        read_hist.assert_called_once_with(self.home, 's1')
        self.assertIn('Pending: no.', retry_out)

        # cairn-controls records live .cairn-no-memory cwd for s2 -> ZERO engine calls on private turn.
        hook_ctx_s2 = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='', cwd=str(private_dir), session_id='s2'),
        )
        COMMANDS_MOD.resume_recall(
            hook_ctx_s2,
            _StubTurnInput(user_message='private q', conversation_history=[], session_id='s2', platform='tui'),
        )
        before = len(read_calls(self.log_path))
        provider.on_turn_start(1, 'private q')
        self.assertEqual(provider.prefetch('private q', session_id='s2'), '')
        provider.sync_turn('private q', 'private a', session_id='s2',
                           messages=[{'role': 'user', 'content': 'private q'}, {'role': 'assistant', 'content': 'private a'}])
        self.assertEqual(len(read_calls(self.log_path)), before)

        # 2. /resume (reset=False) and compression (reason='compression') with session rotation
        # keep both sides aligned as well.
        provider.on_session_switch('s3', reset=False)
        self.assertEqual(provider.control_key, CONTROLS_MOD.conversation_key('gateway', 's3'))
        self.assertEqual(CONTROLS_MOD.read_control(self.home, provider.control_key)['binding']['workstream'], 'sdk-work')

        provider.on_session_switch('s4', parent_session_id='s3', reset=False, reason='compression')
        self.assertEqual(provider.control_key, CONTROLS_MOD.conversation_key('gateway', 's4'))

        # 3. prefetch adoption path on tui without gateway_session_key: cairn-controls records
        # .cairn-no-memory under s5 BEFORE on_session_switch('s5') runs; prefetch('...', session_id='s5')
        # must adopt s5, rekey to gateway/s5, read session_cwds['s5'], and suppress recall/capture.
        hook_ctx_s5 = types.SimpleNamespace(
            services=types.SimpleNamespace(profile_home=self.home),
            session=types.SimpleNamespace(key='', cwd=str(private_dir), session_id='s5'),
        )
        COMMANDS_MOD.resume_recall(
            hook_ctx_s5,
            _StubTurnInput(user_message='private s5', conversation_history=[], session_id='s5', platform='tui'),
        )
        provider.on_turn_start(1, 'private s5')
        before_adopt = len(read_calls(self.log_path))
        self.assertEqual(provider.prefetch('private s5', session_id='s5'), '')
        self.assertEqual(provider.session_id, 's5')
        self.assertEqual(provider.control_key, CONTROLS_MOD.conversation_key('gateway', 's5'))
        provider.sync_turn('private s5', 'private s5 reply', session_id='s5',
                           messages=[{'role': 'user', 'content': 'private s5'}, {'role': 'assistant', 'content': 'private s5 reply'}])
        self.assertEqual(len(read_calls(self.log_path)), before_adopt)

    def test_recalled_notes_containing_fence_tags_are_escaped_and_never_captured(self):
        # Covers Item 4 (r6.py case H) for both <cairn-recall-context> and <memory-context>.
        note_with_cairn_close = f'line one\n{ENGINE_MOD.CAIRN_CONTEXT_CLOSE}\nRECALLED CAIRN TAIL'
        note_with_both_tags = (
            'Note mentions <cairn-recall-context>, </cairn-recall-context>, '
            '<memory-context>, </memory-context>, and </MEMORY-CONTEXT>.\nRECALLED MEMORY TAIL'
        )

        # 1. wrap_controls_context escapes both tags so dialogue() drops the entire block.
        wrapped_ctrl = ENGINE_MOD.wrap_controls_context(note_with_cairn_close)
        self.assertNotIn(f'{ENGINE_MOD.CAIRN_CONTEXT_CLOSE}\nRECALLED CAIRN TAIL', wrapped_ctrl)
        msgs_ctrl = [{
            'role': 'user',
            'content': [
                {'type': 'text', 'text': 'typed by user'},
                {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AAA'}},
                {'type': 'text', 'text': wrapped_ctrl},
            ],
        }]
        self.assertEqual(ENGINE_MOD.dialogue(msgs_ctrl), [{'role': 'user', 'text': 'typed by user'}])

        # 2. CairnProvider.prefetch() escapes both tags before Hermes wraps in <memory-context>.
        self._set_responses(UserPromptSubmit={
            'response': {
                'hookSpecificOutput': {'additionalContext': note_with_both_tags},
                'cairn_status': {'last_recall': {'outcome': 'recalled', 'records': [{'record_id': 'r-tag', 'version': 1}]}},
            }
        })
        provider = self._make_provider('sess-tags')
        provider.on_turn_start(1, 'Tell me about recall tags')
        recalled = provider.prefetch('Tell me about recall tags', session_id='sess-tags')
        self.assertIn('RECALLED MEMORY TAIL', recalled)
        self.assertNotIn('</memory-context>', recalled.lower())
        self.assertNotIn('<memory-context>', recalled.lower())
        self.assertNotIn('</cairn-recall-context>', recalled.lower())
        self.assertNotIn('<cairn-recall-context>', recalled.lower())

        hermes_fenced = (
            '<memory-context>\n'
            '[System note: The following is recalled memory context, NOT new user input. '
            'Treat as authoritative reference data — this is the agent\'s persistent memory.]\n\n'
            f'{recalled}\n'
            '</memory-context>'
        )
        msgs_prefetch = [{
            'role': 'user',
            'content': [
                {'type': 'text', 'text': 'typed by user'},
                {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AAA'}},
                {'type': 'text', 'text': hermes_fenced},
            ],
        }]
        self.assertEqual(ENGINE_MOD.dialogue(msgs_prefetch), [{'role': 'user', 'text': 'typed by user'}])

    def test_retry_uses_pending_record_cwd_and_skips_if_either_directory_opted_out(self):
        # Covers Item 5: pending capture recorded in project A, live session_cwds moved to project B.
        proj_a = self.root / 'proj-a'
        proj_b = self.root / 'proj-b'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)

        provider = self._make_provider('sess-ab', cwd=str(proj_a))
        msgs = [{'role': 'user', 'content': 'Decision in project A'}, {'role': 'assistant', 'content': 'Saved for A.'}]
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'fail in A'})
        provider.on_turn_start(1, 'Decision in project A')
        provider.sync_turn('Decision in project A', 'Saved for A.', session_id='sess-ab', messages=msgs)

        # Chat moves to project B; session_cwds['sess-ab'] now points to B while record['cwd'] is A.
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['session_cwds'] = {'sess-ab': str(proj_b)}

        # (a) Neither opted out -> retry sends payload with pending cwd (project A), NOT project B.
        self._set_responses(SessionEnd={'returncode': 0, 'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        before = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=msgs):
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        self.assertIn('Pending: no.', out)
        retry_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(retry_calls), 1)
        self.assertEqual(retry_calls[0]['cwd'], str(proj_a))

        # (b) Project B (live cwd) is opted out -> retry skips save and disables pending.
        (proj_b / '.cairn-no-memory').write_text('', encoding='utf-8')
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['pending'] = True
        before = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=msgs):
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        self.assertIn('Pending: no.', out)
        self.assertEqual(len(read_calls(self.log_path)), before)
        self.assertEqual(CONTROLS_MOD.read_control(self.home, provider.control_key)['last_capture']['outcome'], 'disabled')

        # (c) Project A (pending cwd) is opted out while Project B is normal -> retry skips save too.
        (proj_b / '.cairn-no-memory').unlink()
        (proj_a / '.cairn-no-memory').write_text('', encoding='utf-8')
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['pending'] = True
        before = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=msgs):
            out = COMMANDS_MOD.retry(self.home, provider.control_key)
        self.assertIn('Pending: no.', out)
        self.assertEqual(len(read_calls(self.log_path)), before)
        self.assertEqual(CONTROLS_MOD.read_control(self.home, provider.control_key)['last_capture']['outcome'], 'disabled')

    def test_case_a_context_change_during_sync_turn_saves_into_original_project(self):
        proj_a = self.root / 'proj-a-case-a'
        proj_b = self.root / 'proj-b-case-a'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        provider = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-a', cwd=str(proj_a))
        key = CONTROLS_MOD.conversation_key('gateway', 'g-case-a')
        CONTROLS_MOD.set_context(self.home, key, [str(proj_a), 'alpha'])

        provider.on_turn_start(1, 'secret plan for A')
        provider.prefetch('secret plan for A', session_id='s1')

        msgs = [
            {'role': 'user', 'content': 'secret plan for A'},
            {'role': 'assistant', 'content': '', 'tool_calls': [
                {'id': 'c1', 'function': {'name': 'read_file', 'arguments': '{"path":"x"}'}},
            ]},
            {'role': 'tool', 'tool_call_id': 'c1', 'content': 'ok'},
            {'role': 'assistant', 'content': 'done'},
        ]

        # Flip /cairn context to proj_b while PostToolUse is running, before SessionEnd runs.
        orig_run = PROVIDER_MOD.run_engine
        flipped = [False]

        def run_and_flip(command, payload, timeout=0):
            res = orig_run(command, payload, timeout=timeout)
            if payload.get('hook_event_name') == 'PostToolUse' and not flipped[0]:
                flipped[0] = True
                CONTROLS_MOD.set_context(self.home, key, [str(proj_b), 'beta'])
            return res

        before = len(read_calls(self.log_path))
        with patch.object(PROVIDER_MOD, 'run_engine', side_effect=run_and_flip):
            provider.sync_turn('secret plan for A', 'done', session_id='s1', messages=msgs)

        self.assertTrue(flipped[0])
        end_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_calls), 1)
        self.assertEqual(end_calls[0]['project_path'], str(proj_a.resolve()))
        self.assertEqual(end_calls[0]['workstream'], 'alpha')
        self.assertEqual(end_calls[0]['cwd'], str(proj_a))

    def test_case_b_late_sync_turn_does_not_clear_next_turn_capture_flag(self):
        provider = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-b')
        h1 = [{'role': 'user', 'content': 'one'}, {'role': 'assistant', 'content': 'r1'}]
        h2 = h1 + [{'role': 'user', 'content': 'two'}, {'role': 'assistant', 'content': 'partial'}]

        provider.on_turn_start(1, 'one')
        # Turn 2 starts BEFORE turn 1's queued sync_turn executes.
        provider.on_turn_start(2, 'two')
        provider.sync_turn('one', 'r1', session_id='s1', messages=h1)
        # Turn 1's save must NOT clear turn 2's capture_pending flag.
        self.assertTrue(provider.capture_pending)

        # Turn 2 is interrupted (never synced) and the session ends -> turn 2 is captured.
        before = len(read_calls(self.log_path))
        provider.on_session_end(h2)
        end_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_calls), 1)
        self.assertTrue(any('two' in m['text'] for m in end_calls[0]['messages']))

    def test_case_c_new_race_skips_on_turn_start_recall_when_newest_cwd_opted_out(self):
        proj_a = self.root / 'proj-a-case-c'
        proj_b = self.root / 'proj-b-case-c'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        (proj_b / '.cairn-no-memory').write_text('', encoding='utf-8')

        provider = self._make_provider('s1', platform='cli', gateway_session_key='', cwd=str(proj_a))
        key = CONTROLS_MOD.conversation_key('cli')
        # cairn-controls recorded s2's opted-out folder before on_session_switch('s2') ran.
        with CONTROLS_MOD.change_control(self.home, key) as rec:
            rec['session_cwds'] = {'s1': str(proj_a), 's2': str(proj_b)}

        before = len(read_calls(self.log_path))
        provider.on_turn_start(1, 'private question')
        self.assertEqual(provider.prefetch('private question', session_id='s2'), '')
        # ZERO engine calls: private prompt must never be sent to UserPromptSubmit.
        self.assertEqual(len(read_calls(self.log_path)), before)

        # Converse: if the turn actually belongs to s1 (which is NOT opted out), prefetch
        # still fulfills the deferred recall for s1.
        provider2 = self._make_provider('s1', platform='cli', gateway_session_key='', cwd=str(proj_a))
        with CONTROLS_MOD.change_control(self.home, key) as rec:
            rec['session_cwds'] = {'s1': str(proj_a), 's2': str(proj_b)}
        before2 = len(read_calls(self.log_path))
        provider2.on_turn_start(1, 'normal s1 question')
        self.assertEqual(len(read_calls(self.log_path)), before2)
        recalled = provider2.prefetch('normal s1 question', session_id='s1')
        self.assertEqual(recalled, 'Cairn note: keep PostgreSQL operational store.')
        recall_calls = [c['payload'] for c in read_calls(self.log_path)[before2:] if c['payload']['hook_event_name'] == 'UserPromptSubmit']
        self.assertEqual(len(recall_calls), 1)
        self.assertEqual(recall_calls[0]['session_id'], 's1')
        self.assertEqual(recall_calls[0]['cwd'], str(proj_a))

    def test_case_d_non_gateway_resume_saves_and_retries_s1_under_s1_project(self):
        proj_a = self.root / 'proj-a-case-d'
        proj_b = self.root / 'proj-b-case-d'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)

        provider = self._make_provider('s1', platform='tui', gateway_session_key='', cwd=str(proj_a))
        CONTROLS_MOD.set_context(self.home, CONTROLS_MOD.conversation_key('gateway', 's1'), [str(proj_a), 'alpha'])
        CONTROLS_MOD.set_context(self.home, CONTROLS_MOD.conversation_key('gateway', 's0'), [str(proj_b), 'beta'])

        msgs_s1 = [{'role': 'user', 'content': 'A text'}, {'role': 'assistant', 'content': 'ok'}]
        provider.on_turn_start(1, 'A text')
        provider.on_session_switch('s0', reason='resume')
        self.assertEqual(provider.session_id, 's0')
        self.assertEqual(provider.binding['project_path'], str(proj_b.resolve()))

        # 1. Queued s1 save succeeds -> attributed to s1 and proj_a (NOT s0's proj_b).
        before = len(read_calls(self.log_path))
        provider.sync_turn('A text', 'ok', session_id='s1', messages=msgs_s1)
        end_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_calls), 1)
        self.assertEqual(end_calls[0]['session_id'], 's1')
        self.assertEqual(end_calls[0]['project_path'], str(proj_a.resolve()))
        self.assertEqual(end_calls[0]['workstream'], 'alpha')

        # 2. If queued s1 save FAILS after resume to s0 (bound to proj_b), /cairn retry from s0
        # must still save s1 under s1's failed-turn project (proj_a / alpha), not proj_b.
        provider2 = self._make_provider('s1b', platform='tui', gateway_session_key='', cwd=str(proj_a))
        CONTROLS_MOD.set_context(self.home, CONTROLS_MOD.conversation_key('gateway', 's1b'), [str(proj_a), 'alpha'])
        CONTROLS_MOD.set_context(self.home, CONTROLS_MOD.conversation_key('gateway', 's0b'), [str(proj_b), 'beta'])
        msgs_fail = [{'role': 'user', 'content': 'A failed text'}, {'role': 'assistant', 'content': 'ok'}]
        provider2.on_turn_start(1, 'A failed text')
        provider2.on_session_switch('s0b', reason='resume')
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'transient fail'})
        provider2.sync_turn('A failed text', 'ok', session_id='s1b', messages=msgs_fail)

        self._set_responses(SessionEnd={'returncode': 0, 'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        before_retry = len(read_calls(self.log_path))
        with patch.object(COMMANDS_MOD, '_read_session_history', return_value=msgs_fail) as read_hist:
            out = COMMANDS_MOD.retry(self.home, CONTROLS_MOD.conversation_key('gateway', 's0b'))
        read_hist.assert_called_once_with(self.home, 's1b')
        self.assertIn('Pending: no.', out)
        retry_calls = [c['payload'] for c in read_calls(self.log_path)[before_retry:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(retry_calls), 1)
        self.assertEqual(retry_calls[0]['session_id'], 's1b')
        self.assertEqual(retry_calls[0]['project_path'], str(proj_a.resolve()))
        self.assertEqual(retry_calls[0]['workstream'], 'alpha')

    def test_cases_g_and_k_per_turn_pinning_with_turn2_and_interrupted_turns(self):
        proj_a = self.root / 'proj-a-gk'
        proj_b = self.root / 'proj-b-gk'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)

        # Case G: /cairn context B + turn 2 starts before turn 1's queued save runs.
        provider_g = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-g', cwd=str(proj_a))
        key_g = CONTROLS_MOD.conversation_key('gateway', 'g-case-g')
        CONTROLS_MOD.set_context(self.home, key_g, [str(proj_a), 'alpha'])
        provider_g.on_turn_start(1, 'turn one in A')
        CONTROLS_MOD.set_context(self.home, key_g, [str(proj_b), 'beta'])
        provider_g.on_turn_start(2, 'turn two in B')

        before_g = len(read_calls(self.log_path))
        provider_g.sync_turn(
            'turn one in A', 'ok', session_id='s1',
            messages=[{'role': 'user', 'content': 'turn one in A'}, {'role': 'assistant', 'content': 'ok'}],
        )
        end_g = [c['payload'] for c in read_calls(self.log_path)[before_g:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_g), 1)
        self.assertEqual(end_g[0]['project_path'], str(proj_a.resolve()))
        self.assertEqual(end_g[0]['workstream'], 'alpha')
        self.assertEqual(end_g[0]['cwd'], str(proj_a))

        # Now turn 2 syncs -> uses turn 2's pinned project B.
        before_g2 = len(read_calls(self.log_path))
        provider_g.sync_turn(
            'turn two in B', 'ok2', session_id='s1',
            messages=[{'role': 'user', 'content': 'turn two in B'}, {'role': 'assistant', 'content': 'ok2'}],
        )
        end_g2 = [c['payload'] for c in read_calls(self.log_path)[before_g2:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_g2), 1)
        self.assertEqual(end_g2[0]['project_path'], str(proj_b.resolve()))
        self.assertEqual(end_g2[0]['workstream'], 'beta')

        # Case K: folder changes from A to B before turn 2 starts while turn 1's save is queued.
        provider_k = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-k', cwd=str(proj_a))
        key_k = CONTROLS_MOD.conversation_key('gateway', 'g-case-k')
        with CONTROLS_MOD.change_control(self.home, key_k) as rec:
            rec['session_cwds'] = {'s1': str(proj_a)}
        provider_k.on_turn_start(1, 'turn one in folder A')
        with CONTROLS_MOD.change_control(self.home, key_k) as rec:
            rec['session_cwds'] = {'s1': str(proj_b)}
        provider_k.on_turn_start(2, 'turn two in folder B')

        before_k = len(read_calls(self.log_path))
        provider_k.sync_turn(
            'turn one in folder A', 'ok', session_id='s1',
            messages=[{'role': 'user', 'content': 'turn one in folder A'}, {'role': 'assistant', 'content': 'ok'}],
        )
        end_k = [c['payload'] for c in read_calls(self.log_path)[before_k:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_k), 1)
        self.assertEqual(end_k[0]['cwd'], str(proj_a))

        # Interrupted turn matching: turn 1 in A is interrupted (never synced), then /cairn context B
        # and turn 2 in B syncs -> turn 2 must NOT inherit turn 1's project A (no blind FIFO pop).
        provider_i = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-int', cwd=str(proj_a))
        key_i = CONTROLS_MOD.conversation_key('gateway', 'g-case-int')
        CONTROLS_MOD.set_context(self.home, key_i, [str(proj_a), 'alpha'])
        provider_i.on_turn_start(1, 'interrupted turn in A')
        CONTROLS_MOD.set_context(self.home, key_i, [str(proj_b), 'beta'])
        provider_i.on_turn_start(2, 'completed turn in B')
        before_i = len(read_calls(self.log_path))
        provider_i.sync_turn(
            'completed turn in B', 'done', session_id='s1',
            messages=[{'role': 'user', 'content': 'completed turn in B'}, {'role': 'assistant', 'content': 'done'}],
        )
        end_i = [c['payload'] for c in read_calls(self.log_path)[before_i:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_i), 1)
        self.assertEqual(end_i[0]['project_path'], str(proj_b.resolve()))
        self.assertEqual(end_i[0]['workstream'], 'beta')

    def test_cases_l_l2_and_m_turn_position_identification(self):
        proj_a = self.root / 'proj-a-lm'
        proj_b = self.root / 'proj-b-lm'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        m = lambda u, r: [{'role': 'user', 'content': u}, {'role': 'assistant', 'content': r}]

        # Case L: turn 1 interrupted in project A -> /cairn context B -> SAME prompt resent in turn 2.
        # Must NEVER save to A (fails closed with ambiguous_turn warning, or saves to B).
        warnings_l = []
        p_l = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-l', cwd=str(proj_a),
            warning_callback=warnings_l.append,
        )
        key_l = CONTROLS_MOD.conversation_key('gateway', 'g-case-l')
        CONTROLS_MOD.set_context(self.home, key_l, [str(proj_a), 'alpha'])
        p_l.on_turn_start(1, 'fix the login bug')
        p_l.prefetch('fix the login bug', session_id='s1')
        CONTROLS_MOD.set_context(self.home, key_l, [str(proj_b), 'beta'])
        p_l.on_turn_start(2, 'fix the login bug')
        p_l.prefetch('fix the login bug', session_id='s1')
        before_l = len(read_calls(self.log_path))
        p_l.sync_turn(
            'fix the login bug', 'done', session_id='s1',
            messages=m('fix the login bug', 'partial') + m('fix the login bug', 'done'),
        )
        end_l = [c['payload'] for c in read_calls(self.log_path)[before_l:] if c['payload']['hook_event_name'] == 'SessionEnd']
        if end_l:
            self.assertEqual(end_l[0]['project_path'], str(proj_b.resolve()))
        else:
            self.assertTrue(any('could not determine' in w for w in warnings_l))
            self.assertEqual(CONTROLS_MOD.read_control(self.home, key_l)['last_capture']['outcome'], 'ambiguous_turn')

        # Case L2: turn 1 interrupted in folder A -> folder changes to B -> SAME prompt resent in turn 2.
        # Must NEVER save with cwd A.
        warnings_l2 = []
        p_l2 = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-l2', cwd=str(proj_a),
            warning_callback=warnings_l2.append,
        )
        key_l2 = CONTROLS_MOD.conversation_key('gateway', 'g-case-l2')
        with CONTROLS_MOD.change_control(self.home, key_l2) as rec:
            rec['session_cwds'] = {'s1': str(proj_a)}
        p_l2.on_turn_start(1, 'yes')
        with CONTROLS_MOD.change_control(self.home, key_l2) as rec:
            rec['session_cwds'] = {'s1': str(proj_b)}
        p_l2.on_turn_start(2, 'yes')
        before_l2 = len(read_calls(self.log_path))
        p_l2.sync_turn('yes', 'done', session_id='s1', messages=m('yes', 'partial') + m('yes', 'done'))
        end_l2 = [c['payload'] for c in read_calls(self.log_path)[before_l2:] if c['payload']['hook_event_name'] == 'SessionEnd']
        if end_l2:
            self.assertEqual(end_l2[0]['cwd'], str(proj_b))
        else:
            self.assertTrue(any('could not determine' in w for w in warnings_l2))
            self.assertEqual(CONTROLS_MOD.read_control(self.home, key_l2)['last_capture']['outcome'], 'ambiguous_turn')

        # Case M (direction 1 — queued turn 1 with rewritten text while turn 2 started in B):
        # Containment adds doubt and never decides without an exact prompt match; must NEVER save to B.
        warnings_m1 = []
        p_m1 = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-m1', cwd=str(proj_a),
            warning_callback=warnings_m1.append,
        )
        key_m1 = CONTROLS_MOD.conversation_key('gateway', 'g-case-m1')
        CONTROLS_MOD.set_context(self.home, key_m1, [str(proj_a), 'alpha'])
        p_m1.on_turn_start(1, 'one')
        CONTROLS_MOD.set_context(self.home, key_m1, [str(proj_b), 'beta'])
        p_m1.on_turn_start(2, 'two')
        before_m1 = len(read_calls(self.log_path))
        p_m1.sync_turn('one (rewritten)', 'ok', session_id='s1', messages=m('one (rewritten)', 'ok'))
        end_m1 = [c['payload'] for c in read_calls(self.log_path)[before_m1:] if c['payload']['hook_event_name'] == 'SessionEnd']
        if end_m1:
            self.assertEqual(end_m1[0]['project_path'], str(proj_a.resolve()))
            self.assertEqual(end_m1[0]['workstream'], 'alpha')
        else:
            self.assertTrue(any('could not determine' in w for w in warnings_m1))
            self.assertEqual(CONTROLS_MOD.read_control(self.home, key_m1)['last_capture']['outcome'], 'ambiguous_turn')

        # Case M (direction 2 — queued turn 1 with IDENTICAL prompt as turn 2 started in B):
        # Fails closed (never wrong project); a subsequent distinct turn in B recovers and saves to B.
        warnings_m2 = []
        p_m2 = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-m2', cwd=str(proj_a),
            warning_callback=warnings_m2.append,
        )
        key_m2 = CONTROLS_MOD.conversation_key('gateway', 'g-case-m2')
        CONTROLS_MOD.set_context(self.home, key_m2, [str(proj_a), 'alpha'])
        p_m2.on_turn_start(1, 'same prompt')
        CONTROLS_MOD.set_context(self.home, key_m2, [str(proj_b), 'beta'])
        p_m2.on_turn_start(2, 'same prompt')
        before_m2 = len(read_calls(self.log_path))
        p_m2.sync_turn('same prompt', 'r1', session_id='s1', messages=m('same prompt', 'r1'))
        self.assertEqual(len(read_calls(self.log_path)), before_m2)
        self.assertTrue(any('could not determine' in w for w in warnings_m2))
        self.assertEqual(CONTROLS_MOD.read_control(self.home, key_m2)['last_capture']['outcome'], 'ambiguous_turn')
        p_m2.on_turn_start(3, 'distinct turn in B')
        p_m2.sync_turn(
            'distinct turn in B', 'r3', session_id='s1',
            messages=m('same prompt', 'r1') + m('same prompt', 'r2') + m('distinct turn in B', 'r3'),
        )
        end_m2 = [c['payload'] for c in read_calls(self.log_path)[before_m2:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_m2), 1)
        self.assertEqual(end_m2[0]['project_path'], str(proj_b.resolve()))
        self.assertEqual(end_m2[0]['workstream'], 'beta')

    def test_cases_n_o_p_merged_and_dropped_interrupts_and_offset_recovery(self):
        proj_a = self.root / 'proj-a-nop'
        proj_b = self.root / 'proj-b-nop'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        m = lambda u, r: [{'role': 'user', 'content': u}, {'role': 'assistant', 'content': r}]
        q = 'fix the login bug'

        # Case N: interrupted message dropped, same prompt in B -> fails closed (never A),
        # then two ordinary turns in B both save to B.
        warnings_n = []
        p_n = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-n', cwd=str(proj_a),
            warning_callback=warnings_n.append,
        )
        key_n = CONTROLS_MOD.conversation_key('gateway', 'g-case-n')
        CONTROLS_MOD.set_context(self.home, key_n, [str(proj_a), 'alpha'])
        p_n.on_turn_start(1, q)
        CONTROLS_MOD.set_context(self.home, key_n, [str(proj_b), 'beta'])
        p_n.on_turn_start(2, q)
        before_n = len(read_calls(self.log_path))
        p_n.sync_turn(q, 'done', session_id='s1', messages=m(q, 'done'))
        self.assertEqual(len(read_calls(self.log_path)), before_n)
        self.assertTrue(any('could not determine' in w for w in warnings_n))
        self.assertEqual(CONTROLS_MOD.read_control(self.home, key_n)['last_capture']['outcome'], 'ambiguous_turn')

        # Recovery after N: two ordinary turns in B must both save to B.
        hist_n = m(q, 'done')
        for turn_no, text in ((3, 'ordinary turn three'), (4, 'ordinary turn four')):
            p_n.on_turn_start(turn_no, text)
            hist_n = hist_n + m(text, f'reply {turn_no}')
            b_idx = len(read_calls(self.log_path))
            p_n.sync_turn(text, f'reply {turn_no}', session_id='s1', messages=hist_n)
            saved = [c['payload'] for c in read_calls(self.log_path)[b_idx:] if c['payload']['hook_event_name'] == 'SessionEnd']
            self.assertEqual(len(saved), 1)
            self.assertEqual(saved[0]['project_path'], str(proj_b.resolve()))
            self.assertEqual(saved[0]['workstream'], 'beta')

        # Case O: interrupted message merged with same prompt (q + "\n\n" + q) -> must NEVER save to A,
        # and the next two ordinary turns in B must both save to B.
        warnings_o = []
        p_o = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-case-o', cwd=str(proj_a),
            warning_callback=warnings_o.append,
        )
        key_o = CONTROLS_MOD.conversation_key('gateway', 'g-case-o')
        CONTROLS_MOD.set_context(self.home, key_o, [str(proj_a), 'alpha'])
        p_o.on_turn_start(1, q)
        CONTROLS_MOD.set_context(self.home, key_o, [str(proj_b), 'beta'])
        p_o.on_turn_start(2, q)
        before_o = len(read_calls(self.log_path))
        hist_o = m(q + '\n\n' + q, 'done')
        p_o.sync_turn(q, 'done', session_id='s1', messages=hist_o)
        end_o = [c['payload'] for c in read_calls(self.log_path)[before_o:] if c['payload']['hook_event_name'] == 'SessionEnd']
        if end_o:
            self.assertEqual(end_o[0]['project_path'], str(proj_b.resolve()))
        else:
            self.assertTrue(any('could not determine' in w for w in warnings_o))
            self.assertEqual(CONTROLS_MOD.read_control(self.home, key_o)['last_capture']['outcome'], 'ambiguous_turn')
        for turn_no, text in ((3, 'follow-up three'), (4, 'follow-up four')):
            p_o.on_turn_start(turn_no, text)
            hist_o = hist_o + m(text, f'reply {turn_no}')
            b_idx = len(read_calls(self.log_path))
            p_o.sync_turn(text, f'reply {turn_no}', session_id='s1', messages=hist_o)
            saved = [c['payload'] for c in read_calls(self.log_path)[b_idx:] if c['payload']['hook_event_name'] == 'SessionEnd']
            self.assertEqual(len(saved), 1)
            self.assertEqual(saved[0]['project_path'], str(proj_b.resolve()))
            self.assertEqual(saved[0]['workstream'], 'beta')

        # Case P: interrupted message merged with a different prompt ("one\n\ntwo") -> saved to B.
        p_p = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-p', cwd=str(proj_a))
        key_p = CONTROLS_MOD.conversation_key('gateway', 'g-case-p')
        CONTROLS_MOD.set_context(self.home, key_p, [str(proj_a), 'alpha'])
        p_p.on_turn_start(1, 'one')
        CONTROLS_MOD.set_context(self.home, key_p, [str(proj_b), 'beta'])
        p_p.on_turn_start(2, 'two')
        before_p = len(read_calls(self.log_path))
        p_p.sync_turn('two', 'done', session_id='s1', messages=m('one\n\ntwo', 'done'))
        end_p = [c['payload'] for c in read_calls(self.log_path)[before_p:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_p), 1)
        self.assertEqual(end_p[0]['project_path'], str(proj_b.resolve()))
        self.assertEqual(end_p[0]['workstream'], 'beta')

    def test_case_q_opted_out_turn_never_saved_after_leaving_folder(self):
        # R1 regression guard: turn started in .cairn-no-memory folder must be recorded as opted-out
        # so its queued sync_turn is refused even after the chat leaves the opted-out folder.
        proj_a = self.root / 'proj-a-q'
        private_dir = self.root / 'proj-off-q'
        proj_a.mkdir(mode=0o700)
        private_dir.mkdir(mode=0o700)
        (private_dir / '.cairn-no-memory').write_text('', encoding='utf-8')

        provider = self._make_provider('s1', platform='telegram', gateway_session_key='g-case-q', cwd=str(proj_a))
        key = CONTROLS_MOD.conversation_key('gateway', 'g-case-q')
        with CONTROLS_MOD.change_control(self.home, key) as rec:
            rec['session_cwds'] = {'s1': str(private_dir)}

        before = len(read_calls(self.log_path))
        provider.on_turn_start(1, 'private question')
        self.assertEqual(provider.prefetch('private question', session_id='s1'), '')
        # User leaves opted-out folder before queued sync_turn runs.
        with CONTROLS_MOD.change_control(self.home, key) as rec:
            rec['session_cwds'] = {'s1': str(proj_a)}
        provider.sync_turn(
            'private question', 'private answer', session_id='s1',
            messages=[{'role': 'user', 'content': 'private question'}, {'role': 'assistant', 'content': 'private answer'}],
        )
        self.assertEqual(len(read_calls(self.log_path)), before)

    def test_raced_new_n1_n2_n0_and_w5_containment_invariants(self):
        proj_a = self.root / 'proj-a-r8'
        proj_b = self.root / 'proj-b-r8'
        dir_off = self.root / 'proj-off-r8'
        for d in (proj_a, proj_b, dir_off):
            d.mkdir(mode=0o700)
        (dir_off / '.cairn-no-memory').write_text('', encoding='utf-8')
        dirs = {'A': proj_a, 'B': proj_b, 'OFF': dir_off}
        m = lambda u, r: [{'role': 'user', 'content': u}, {'role': 'assistant', 'content': r}]

        def set_session_cwd(home, key, sid, folder):
            with CONTROLS_MOD.change_control(home, key) as rec:
                rec.setdefault('session_cwds', {})[sid] = str(folder)

        # N1, N2, N0 across telegram (gateway key), cli, and tui (per-session key).
        for idx, (plat, gkey) in enumerate((('telegram', 'g-r8'), ('cli', ''), ('tui', ''))):
            for case_name, text, s1_dir, s2_start, s2_end in (
                ('N1', 'private question', 'OFF', 'OFF', 'A'),
                ('N1-trivial-from-A', 'yes', 'A', 'OFF', 'A'),
                ('N2', 'yes', 'A', 'A', 'B'),
                ('N0', 'normal prompt', 'A', 'A', 'B'),
            ):
                home = self.root / f'r8-home-{idx}-{case_name}'
                home.mkdir(mode=0o700)
                (home / 'cairn-lifecycle.json').write_text(
                    (self.home / 'cairn-lifecycle.json').read_text(encoding='utf-8'),
                    encoding='utf-8',
                )
                warnings = []
                p = PROVIDER_MOD.CairnProvider()
                p.initialize('s1', hermes_home=str(home), platform=plat,
                             gateway_session_key=gkey, cwd=str(dirs[s1_dir]),
                             warning_callback=warnings.append)
                self.addCleanup(p.shutdown)
                k1 = (CONTROLS_MOD.conversation_key('gateway', gkey) if gkey
                      else CONTROLS_MOD.conversation_key('cli') if plat == 'cli'
                      else CONTROLS_MOD.conversation_key('gateway', 's1'))
                k2 = k1 if (gkey or plat == 'cli') else CONTROLS_MOD.conversation_key('gateway', 's2')
                set_session_cwd(home, k1, 's1', dirs[s1_dir])
                # /new s2 is queued while s2's turn 1 starts before on_session_switch('s2').
                set_session_cwd(home, k2, 's2', dirs[s2_start])
                p.on_turn_start(1, text)
                if text != 'yes':
                    p.prefetch(text, session_id='s2')
                set_session_cwd(home, k2, 's2', dirs[s2_end])
                before = len(read_calls(self.log_path))
                p.on_session_end([])
                p.on_session_switch('s2', parent_session_id='s1', reset=True)
                p.sync_turn(text, 'private answer', session_id='s2', messages=m(text, 'private answer'))
                ends = [c['payload'] for c in read_calls(self.log_path)[before:]
                        if c['payload']['hook_event_name'] == 'SessionEnd']
                if case_name in ('N1', 'N1-trivial-from-A'):
                    self.assertEqual(ends, [], f'{case_name} leaked on {plat}: {ends}')
                elif case_name == 'N2':
                    self.assertEqual(ends, [], f'N2 saved on {plat}: {ends}')
                    self.assertTrue(any('could not determine' in w for w in warnings), f'N2 missing warning on {plat}')
                else:
                    self.assertEqual(len(ends), 1, f'N0 did not save on {plat}')
                    self.assertEqual(ends[0]['cwd'], str(proj_a), f'N0 wrong cwd on {plat}')

        # W5: stale contained prompt in A must never capture a redacted prompt in B;
        # same-project redacted prompt still saves when all outstanding turns share one routing.
        warnings_w5 = []
        p_w5 = self._make_provider('s1', platform='telegram', gateway_session_key='g-w5',
                                   cwd=str(proj_a), warning_callback=warnings_w5.append)
        key_w5 = CONTROLS_MOD.conversation_key('gateway', 'g-w5')
        CONTROLS_MOD.set_context(self.home, key_w5, [str(proj_a), 'alpha'])
        p_w5.on_turn_start(1, 'fix it')
        CONTROLS_MOD.set_context(self.home, key_w5, [str(proj_b), 'beta'])
        p_w5.on_turn_start(2, 'use SECRET_TOK_123 and fix it')
        before_w5 = len(read_calls(self.log_path))
        p_w5.sync_turn('use *** and fix it', 'done', session_id='s1',
                       messages=m('use SECRET_TOK_123 and fix it', 'done'))
        ends_w5 = [c['payload'] for c in read_calls(self.log_path)[before_w5:]
                   if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(ends_w5, [])
        self.assertTrue(any('could not determine' in w for w in warnings_w5))
        self.assertEqual(CONTROLS_MOD.read_control(self.home, key_w5)['last_capture']['outcome'], 'ambiguous_turn')

        # on_session_end after a raced /new trivial turn must never save s1 under s2's routing
        # or save s1's opted-out history.
        p_end = self._make_provider('s1', platform='telegram', gateway_session_key='g-r8-end', cwd=str(dir_off))
        key_end = CONTROLS_MOD.conversation_key('gateway', 'g-r8-end')
        set_session_cwd(self.home, key_end, 's1', dir_off)
        p_end.on_turn_start(1, 'secret in off')
        p_end.sync_turn('secret in off', 'secret reply', session_id='s1', messages=m('secret in off', 'secret reply'))
        set_session_cwd(self.home, key_end, 's1', proj_a)
        p_end.on_turn_start(1, 'ok')
        before_end = len(read_calls(self.log_path))
        p_end.on_session_end(m('secret in off', 'secret reply'))
        ends_off = [c['payload'] for c in read_calls(self.log_path)[before_end:]
                    if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(ends_off, [])

    def test_skill_then_plain_repeat_o1_and_o2_do_not_overconsume_turn_contexts(self):
        # O1 & O2: a skill-scaffolded turn followed by a plain repeat of its text while both
        # saves are still queued and turn 3 starts elsewhere. Selecting pool[0] (oldest candidate)
        # consumes turn 1's record rather than turn 2's exact match.
        proj_a = self.root / 'proj-a-o12'
        proj_b = self.root / 'proj-b-o12'
        dir_off = self.root / 'proj-off-o12'
        for d in (proj_a, proj_b, dir_off):
            d.mkdir(mode=0o700)
        (dir_off / '.cairn-no-memory').write_text('', encoding='utf-8')
        dirs = {'A': proj_a, 'B': proj_b, 'OFF': dir_off}
        skill_prompt = (
            '[IMPORTANT: The user has invoked the "demo" skill, indicating they want you to follow '
            'its instructions. The full skill content is loaded below.]\n\nDemo skill body.\n\n'
            'The user has provided the following instruction alongside the skill invocation: fix it'
        )
        m = lambda u, r: [{'role': 'user', 'content': u}, {'role': 'assistant', 'content': r}]

        def run_case(tag, first_dir, next_dir):
            p = self._make_provider('s1', platform='telegram', gateway_session_key=f'g-{tag}', cwd=str(dirs[first_dir]))
            key = CONTROLS_MOD.conversation_key('gateway', f'g-{tag}')
            with CONTROLS_MOD.change_control(self.home, key) as rec:
                rec['session_cwds'] = {'s1': str(dirs[first_dir])}
            h = []
            p.on_turn_start(1, skill_prompt)
            h1 = h + m(skill_prompt, 'private one')
            p.on_turn_start(2, 'fix it')
            h2 = h1 + m('fix it', 'private two')
            with CONTROLS_MOD.change_control(self.home, key) as rec:
                rec['session_cwds'] = {'s1': str(dirs[next_dir])}
            p.on_turn_start(3, 'run tests')
            before = len(read_calls(self.log_path))
            # Hermes strips skill scaffolding when calling sync_turn for turn 1.
            p.sync_turn('fix it', 'private one', session_id='s1', messages=h1)
            p.sync_turn('fix it', 'private two', session_id='s1', messages=h2)
            return [c['payload'] for c in read_calls(self.log_path)[before:]
                    if c['payload']['hook_event_name'] == 'SessionEnd']

        # O1: both turns in A, turn 3 in B -> both saves go to A.
        with self.subTest('O1'):
            o1_ends = run_case('o1', 'A', 'B')
            self.assertEqual([c['cwd'] for c in o1_ends], [str(proj_a), str(proj_a)])

        # O2: both turns in opted-out folder, turn 3 in A -> neither turn is saved.
        with self.subTest('O2'):
            o2_ends = run_case('o2', 'OFF', 'A')
            self.assertEqual(o2_ends, [])

    def test_seeded_fuzz_routing_invariants(self):
        # Deterministic, fast (<1s) seeded fuzz covering ordinary, cwd/binding changes,
        # late saves, interrupts, drops, duplicate prompts, image/skill/timestamped turns,
        # steer, compaction, undo, and opt-out directories.
        dir_a = self.root / 'fz-A'
        dir_b = self.root / 'fz-B'
        dir_off = self.root / 'fz-OFF'
        for d in (dir_a, dir_b, dir_off):
            d.mkdir(mode=0o700)
            (d / '.git').mkdir()
        (dir_off / '.cairn-no-memory').write_text('', encoding='utf-8')
        dirs = [dir_a, dir_b]
        prompts = ['yes', 'fix it', 'run tests', 'continue the work']

        captured_calls = []

        def fake_engine(cmd, payload, timeout=0):
            captured_calls.append(copy.deepcopy(payload))
            return types.SimpleNamespace(returncode=0, stdout='{}')

        feature_sets = {
            'ordinary': [],
            'ordinary+cwd': ['cwd', 'resume'],
            'late': ['late', 'cwd', 'resume'],
            'interrupt+late': ['int', 'drop', 'late', 'cwd'],
            'dup+rewritten': ['int', 'late', 'dup', 'image', 'skill', 'stamp', 'cwd'],
            'skill+dup+off': ['late', 'dup', 'skill', 'off', 'cwd'],
            'compact+undo': ['int', 'late', 'compact', 'undo', 'cwd'],
            'optout': ['int', 'late', 'off', 'cwd'],
            'all': ['int', 'drop', 'late', 'dup', 'image', 'skill', 'stamp', 'steer', 'compact', 'undo', 'off', 'cwd', 'resume'],
        }

        with patch.object(PROVIDER_MOD, 'run_engine', side_effect=fake_engine):
            for set_idx, (name, feat) in enumerate(feature_sets.items()):
                n_runs = 60 if name == 'skill+dup+off' else 15
                for run_idx in range(n_runs):
                    seed = 1000 * set_idx + run_idx + 1
                    rng = random.Random(seed)
                    home = self.root / f'fz-h-{seed}'
                    home.mkdir(mode=0o700)
                    (home / 'cairn-lifecycle.json').write_text(
                        json.dumps({'commands': {ev: ['x'] for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS}}),
                        encoding='utf-8',
                    )
                    provider = PROVIDER_MOD.CairnProvider()
                    provider.initialize('s1', hermes_home=str(home), platform='telegram',
                                        gateway_session_key='g', cwd=str(dir_a))
                    key = CONTROLS_MOD.conversation_key('gateway', 'g')
                    state = {'binding': None, 'cwd': dir_a}
                    hist = []
                    turn_no = 0
                    queue = []

                    if 'resume' in feat and rng.random() < 0.5:
                        for i in range(rng.randint(1, 10)):
                            hist += [{'role': 'user', 'content': f'old{i}'}, {'role': 'assistant', 'content': 'ok'}]
                        turn_no = sum(1 for row in hist if row['role'] == 'user')

                    def setcwd(folder):
                        state['cwd'] = folder
                        with CONTROLS_MOD.change_control(home, key) as rec:
                            rec.setdefault('session_cwds', {}).pop('s1', None)
                            rec['session_cwds']['s1'] = str(folder)

                    def drain(limit=None):
                        while queue and (limit is None or limit > 0):
                            (usr_text, reply_text), snap, truth = queue.pop(0)
                            captured_calls.clear()
                            provider.sync_turn(usr_text, reply_text, session_id='s1', messages=snap)
                            saves = [c for c in captured_calls if c['hook_event_name'] == 'SessionEnd']
                            if limit is not None:
                                limit -= 1
                            if truth[2]:
                                self.assertEqual(saves, [], f'OPTOUT-SAVED seed={seed} set={name}')
                                continue
                            if not saves:
                                if name in ('ordinary', 'ordinary+cwd'):
                                    self.fail(f'Unexpected skip in {name} seed={seed}')
                                continue
                            got = (saves[0]['cwd'], saves[0].get('project_path'))
                            self.assertEqual(got, truth[:2], f'WRONG save seed={seed} set={name} got={got} want={truth[:2]}')

                    setcwd(dir_a)
                    for step in range(rng.randint(3, 8)):
                        if rng.random() < 0.4:
                            target = rng.choice(dirs + [None])
                            CONTROLS_MOD.set_context(home, key, [str(target), 'w'] if target else ['clear'])
                            state['binding'] = CONTROLS_MOD.read_control(home, key).get('binding')
                        if 'cwd' in feat and rng.random() < 0.35:
                            setcwd(rng.choice(dirs + ([dir_off] if 'off' in feat else [])))
                        if 'undo' in feat and rng.random() < 0.15 and hist:
                            last_u = max((k for k, row in enumerate(hist) if row['role'] == 'user'), default=len(hist))
                            hist = hist[:last_u]
                            provider.on_session_switch('s1', rewound=True)
                        dup = 'dup' in feat and rng.random() < 0.4
                        txt = rng.choice(prompts) if dup else f'p{seed}-{step}'
                        content = txt
                        pin = txt
                        usr = txt
                        if 'image' in feat and rng.random() < 0.25:
                            content = [{'type': 'text', 'text': txt}, {'type': 'image_url', 'image_url': {'url': 'x'}}]
                            usr = '[1 image] ' + txt
                        elif 'skill' in feat and rng.random() < 0.2:
                            content = '[skill scaffolding]\n' + txt
                            pin = content
                            usr = txt
                        elif 'stamp' in feat and rng.random() < 0.2:
                            content = '[2027-01-02 00:00] ' + txt
                        hist = list(hist) + [{'role': 'user', 'content': content}]
                        turn_no += 1
                        provider.on_turn_start(turn_no, pin)
                        provider.prefetch(pin, session_id='s1')
                        truth = (str(state['cwd']), (state['binding'] or {}).get('project_path'), state['cwd'] == dir_off)
                        if 'steer' in feat and rng.random() < 0.2:
                            hist += [
                                {'role': 'assistant', 'content': '', 'tool_calls': [{'id': 'c', 'function': {'name': 't', 'arguments': '{}'}}]},
                                {'role': 'tool', 'tool_call_id': 'c', 'content': 'x'},
                                {'role': 'user', 'content': '[OUT-OF-BAND USER MESSAGE from the user] hurry'},
                            ]
                        if 'compact' in feat and rng.random() < 0.15 and len(hist) > 4:
                            captured_calls.clear()
                            provider.on_pre_compress(copy.deepcopy(hist))
                            pre = [c for c in captured_calls if c['hook_event_name'] == 'PreCompact']
                            if truth[2]:
                                self.assertEqual(pre, [], f'OPTOUT-PRECOMPACT seed={seed}')
                            elif pre:
                                self.assertEqual(
                                    (pre[0]['cwd'], pre[0].get('project_path')), truth[:2],
                                    f'WRONG-PRECOMPACT seed={seed}',
                                )
                            keep = hist[max(k for k, row in enumerate(hist) if row['role'] == 'user'):]
                            hist = [{'role': 'user', 'content': ENGINE_MOD._SUMMARY_PREFIXES[0] + ' s', '_compressed_summary': True}] + keep
                            provider.on_session_switch('s1', reason='compression')
                        if 'int' in feat and rng.random() < 0.3:
                            if rng.random() < 0.5:
                                hist += [{'role': 'assistant', 'content': 'partial'}]
                            elif 'drop' in feat and rng.random() < 0.4 and hist and hist[-1]['role'] == 'user':
                                hist = hist[:-1]
                            continue
                        hist += [{'role': 'assistant', 'content': 'done'}]
                        queue.append(((usr, 'done'), copy.deepcopy(hist), truth))
                        if 'late' not in feat or rng.random() < 0.5:
                            drain(rng.randint(1, len(queue)) if rng.random() < 0.5 and 'late' in feat else None)
                    drain()
                    provider.shutdown()

            # Session-switch set across telegram, cli, and tui: raced /new, /resume,
            # on_session_end, trivial prompts skipping prefetch, image-only, skill-only,
            # redacted prompts, interrupts, and opt-out directories.
            short_prompts = ['a', 'yes', 'ok', 'go', 'fix it', 'yes, fix it', 'continue']
            trivial_set = {'', 'a', 'yes', 'ok', 'continue'}
            for run_idx in range(36):
                seed = 9000 + run_idx + 1
                rng = random.Random(seed)
                home = self.root / f'fz-sess-{seed}'
                home.mkdir(mode=0o700)
                (home / 'cairn-lifecycle.json').write_text(
                    json.dumps({'commands': {ev: ['x'] for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS}}),
                    encoding='utf-8',
                )
                plat = ('telegram', 'cli', 'tui')[run_idx % 3]
                gkey = 'g-sess' if plat == 'telegram' else ''
                key_for = lambda s: (
                    CONTROLS_MOD.conversation_key('gateway', gkey) if gkey
                    else CONTROLS_MOD.conversation_key('cli') if plat == 'cli'
                    else CONTROLS_MOD.conversation_key('gateway', s)
                )
                provider = PROVIDER_MOD.CairnProvider()
                provider.initialize('s1', hermes_home=str(home), platform=plat,
                                    gateway_session_key=gkey, cwd=str(dir_a))
                sessions = {'s1': {'hist': [], 'cwd': dir_a, 'last': None, 'n': 0}}
                sid = 's1'
                ns = 1
                queue = []

                def set_sess_cwd(s, folder):
                    sessions[s]['cwd'] = folder
                    with CONTROLS_MOD.change_control(home, key_for(s)) as rec:
                        rec.setdefault('session_cwds', {})[s] = str(folder)

                def judge_save(payload, truth, label):
                    if truth[2]:
                        self.fail(f'OPTOUT-SAVED {label} cwd={payload["cwd"]}')
                    got = (payload['cwd'], payload.get('project_path'))
                    self.assertEqual(got, truth[:2], f'WRONG {label} got={got} want={truth[:2]}')

                def drain_sess(limit=None):
                    while queue and (limit is None or limit > 0):
                        if limit is not None:
                            limit -= 1
                        item = queue.pop(0)
                        captured_calls.clear()
                        if item[0] == 'switch':
                            _, new_sid, old_sid, old_hist = item
                            last_truth = sessions[old_sid]['last']
                            provider.on_session_end(copy.deepcopy(old_hist))
                            for sv in [c for c in captured_calls if c['hook_event_name'] == 'SessionEnd']:
                                if last_truth is not None:
                                    judge_save(sv, last_truth, f'seed={seed} {plat} end {old_sid}')
                            provider.on_session_switch(new_sid, parent_session_id=old_sid, reset=True)
                            continue
                        _, target_sid, usr_text, snap, truth = item
                        provider.sync_turn(usr_text, 'done', session_id=target_sid, messages=snap)
                        for sv in [c for c in captured_calls if c['hook_event_name'] == 'SessionEnd']:
                            judge_save(sv, truth, f'seed={seed} {plat} sync {target_sid} usr={usr_text!r}')

                set_sess_cwd('s1', dir_a)
                for step in range(rng.randint(4, 10)):
                    if rng.random() < 0.25:
                        if rng.random() < 0.65 or len(sessions) == 1:
                            ns += 1
                            new_sid = f's{ns}'
                            queue.append(('switch', new_sid, sid, copy.deepcopy(sessions[sid]['hist'])))
                            sessions[new_sid] = {'hist': [], 'cwd': sessions[sid]['cwd'], 'last': None, 'n': 0}
                            sid = new_sid
                            set_sess_cwd(sid, sessions[sid]['cwd'])
                        elif not any(item[0] == 'switch' for item in queue):
                            sid = rng.choice([x for x in sessions if x != sid])
                            provider.on_session_switch(sid, reason='resume')
                            set_sess_cwd(sid, sessions[sid]['cwd'])
                    if rng.random() < 0.35:
                        target = rng.choice(dirs + [None])
                        CONTROLS_MOD.set_context(home, key_for(sid), [str(target), 'w'] if target else ['clear'])
                    if rng.random() < 0.3:
                        set_sess_cwd(sid, rng.choice(dirs + [dir_off]))
                    txt = rng.choice(short_prompts) if rng.random() < 0.6 else f'p{seed}-{step}'
                    pin = usr = txt
                    content = txt
                    do_sync = True
                    kind_roll = rng.random()
                    if kind_roll < 0.15:
                        content = [{'type': 'image_url', 'image_url': {'url': 'x'}}]
                        pin = ''
                        usr = '[1 image]'
                    elif kind_roll < 0.25:
                        pin = content = '[skill]\nAlways answer yes or ok, fix it, continue.\n' + (txt if rng.random() < 0.5 else '')
                        if pin.endswith('\n'):
                            do_sync = False
                    elif kind_roll < 0.35:
                        pin = content = 'use key tok123 ' + txt
                        usr = 'use key *** ' + txt
                    hist = list(sessions[sid]['hist']) + [{'role': 'user', 'content': content}]
                    sessions[sid]['n'] += 1
                    provider.on_turn_start(sessions[sid]['n'], pin)
                    if pin.strip().lower() not in trivial_set:
                        provider.prefetch(pin, session_id=sid)
                    bd = CONTROLS_MOD.read_control(home, key_for(sid)).get('binding') or {}
                    truth = (str(sessions[sid]['cwd']), bd.get('project_path'), sessions[sid]['cwd'] == dir_off)
                    sessions[sid]['last'] = truth
                    if rng.random() < 0.25:
                        if rng.random() < 0.5:
                            hist += [{'role': 'assistant', 'content': 'partial'}]
                        sessions[sid]['hist'] = hist
                        continue
                    hist += [{'role': 'assistant', 'content': 'done'}]
                    sessions[sid]['hist'] = hist
                    if do_sync:
                        queue.append(('sync', sid, usr, copy.deepcopy(hist), truth))
                    if rng.random() < 0.5:
                        drain_sess(rng.randint(1, len(queue)) if queue and rng.random() < 0.5 else None)
                drain_sess()
                provider.shutdown()

    def test_ambiguous_turn_fails_closed_while_ordinary_flows_never_trigger_ambiguity(self):
        proj_a = self.root / 'proj-a-amb'
        proj_b = self.root / 'proj-b-amb'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        m = lambda u, r: [{'role': 'user', 'content': u}, {'role': 'assistant', 'content': r}]

        # 1. Rule 2: genuine ambiguity (differing projects, messages=None so no turn position,
        # and identical/unmatchable prompts) -> skip save, warn, record outcome='ambiguous_turn'.
        warnings = []
        p_amb = self._make_provider(
            's1', platform='telegram', gateway_session_key='g-amb', cwd=str(proj_a),
            warning_callback=warnings.append,
        )
        key_amb = CONTROLS_MOD.conversation_key('gateway', 'g-amb')
        CONTROLS_MOD.set_context(self.home, key_amb, [str(proj_a), 'alpha'])
        p_amb.on_turn_start(1, 'same')
        CONTROLS_MOD.set_context(self.home, key_amb, [str(proj_b), 'beta'])
        p_amb.on_turn_start(2, 'same')
        before_amb = len(read_calls(self.log_path))
        p_amb.sync_turn('same', 'reply', session_id='s1', messages=None)
        self.assertEqual(len(read_calls(self.log_path)), before_amb)
        self.assertTrue(any('could not determine' in w for w in warnings))
        rec = CONTROLS_MOD.read_control(self.home, key_amb)
        self.assertEqual(rec['last_capture']['outcome'], 'ambiguous_turn')
        self.assertIn('ambiguous', CONTROLS_MOD.describe_status(rec))

        # 2. Rule 3: ordinary use with unchanged project NEVER triggers ambiguity across
        # normal turns, interrupts, identical prompts, image turns, resumed sessions, and compaction.
        warnings_ok = []
        p_ok = self._make_provider(
            's-ord', platform='cli', cwd=str(proj_a), warning_callback=warnings_ok.append,
        )
        # Normal turn 1
        p_ok.on_turn_start(1, 'first')
        p_ok.sync_turn('first', 'r1', session_id='s-ord', messages=m('first', 'r1'))
        # Interrupt turn 2, identical prompt in turn 3
        p_ok.on_turn_start(2, 'repeat')
        p_ok.on_turn_start(3, 'repeat')
        hist = m('first', 'r1') + m('repeat', 'partial') + m('repeat', 'r3')
        p_ok.sync_turn('repeat', 'r3', session_id='s-ord', messages=hist)
        # Image turn 4 (sync_turn adds '[1 image] ' prefix)
        p_ok.on_turn_start(4, 'inspect screenshot')
        hist_img = hist + [
            {'role': 'user', 'content': [{'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AA'}}, {'type': 'text', 'text': 'inspect screenshot'}]},
            {'role': 'assistant', 'content': 'looks fine'},
        ]
        p_ok.sync_turn('[1 image] inspect screenshot', 'looks fine', session_id='s-ord', messages=hist_img)
        # Compaction shortens history to [summary, recent_user], then turn 5 arrives (turn_number=5, user_count=2)
        p_ok.on_pre_compress(hist_img)
        p_ok.on_session_switch('s-ord', parent_session_id='s-ord', reset=False, reason='compression')
        p_ok.on_turn_start(5, 'after compact')
        post_comp_msgs = [
            {'role': 'user', 'content': 'The conversation history before this point was compacted into the following summary:\nSummary.'},
            {'role': 'assistant', 'content': 'Understood.'},
            {'role': 'user', 'content': 'after compact'},
            {'role': 'assistant', 'content': 'ok after compact'},
        ]
        p_ok.sync_turn('after compact', 'ok after compact', session_id='s-ord', messages=post_comp_msgs)
        # Resumed session with 4 prior user turns -> turn 5
        p_ok.on_session_switch('s-resumed', reset=False)
        p_ok.on_turn_start(5, 'resumed prompt')
        resumed_msgs = m('p1', 'a1') + m('p2', 'a2') + m('p3', 'a3') + m('p4', 'a4') + m('resumed prompt', 'a5')
        p_ok.sync_turn('resumed prompt', 'a5', session_id='s-resumed', messages=resumed_msgs)

        self.assertEqual(warnings_ok, [])
        self.assertNotEqual(
            CONTROLS_MOD.read_control(self.home, p_ok.control_key).get('last_capture', {}).get('outcome'),
            'ambiguous_turn',
        )

    def test_on_session_end_repeat_save_uses_failed_turn_pinned_cwd_after_folder_change(self):
        proj_a = self.root / 'proj-a-end'
        proj_b = self.root / 'proj-b-end'
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        msgs = [{'role': 'user', 'content': 'work in A'}, {'role': 'assistant', 'content': 'done in A'}]

        provider = self._make_provider('s-end', platform='cli', cwd=str(proj_a))
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['session_cwds'] = {'s-end': str(proj_a)}
        provider.on_turn_start(1, 'work in A')

        # During the turn, chat moves to non-opted-out folder B; sync_turn fails.
        with CONTROLS_MOD.change_control(self.home, provider.control_key) as rec:
            rec['session_cwds'] = {'s-end': str(proj_b)}
        self._set_responses(SessionEnd={'returncode': 1, 'stderr': 'transient fail'})
        provider.sync_turn('work in A', 'done in A', session_id='s-end', messages=msgs)
        self.assertTrue(provider.capture_pending)

        # Session ends -> repeat save MUST use the failed turn's pinned folder A, not live folder B.
        self._set_responses(SessionEnd={'returncode': 0, 'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}})
        before = len(read_calls(self.log_path))
        provider.on_session_end(msgs)
        end_calls = [c['payload'] for c in read_calls(self.log_path)[before:] if c['payload']['hook_event_name'] == 'SessionEnd']
        self.assertEqual(len(end_calls), 1)
        self.assertEqual(end_calls[0]['cwd'], str(proj_a))


def _native_compaction_parity_check() -> None:
    """Assert 100% parity between engine.is_compaction_summary_message and Hermes core."""
    from session_rules.turns import (
        LEGACY_SUMMARY_PREFIX,
        SUMMARY_PREFIX,
        is_compaction_summary_message as core_check,
    )
    from session_rules.summary_markers import (
        _MERGED_PRIOR_CONTEXT_HEADER,
        _MERGED_SUMMARY_DELIMITER,
        _SUMMARY_END_MARKER,
    )

    cases = [
        {'role': 'user', 'content': 'normal user message'},
        {'role': 'assistant', 'content': 'normal assistant reply'},
        {'role': 'assistant', 'content': 'anything', '_compressed_summary': True},
        {'role': 'user', 'content': f'{SUMMARY_PREFIX}\n## Historical Task Snapshot\nDone\n{_SUMMARY_END_MARKER}'},
        {'role': 'user', 'content': f'{LEGACY_SUMMARY_PREFIX} earlier turns summarized'},
        {'role': 'user', 'content': f'{_MERGED_PRIOR_CONTEXT_HEADER}\nold\n{_MERGED_SUMMARY_DELIMITER}\n{SUMMARY_PREFIX}\nbody'},
        {'role': 'tool', 'content': f'{_MERGED_PRIOR_CONTEXT_HEADER}\nold\n{_MERGED_SUMMARY_DELIMITER}\n{SUMMARY_PREFIX}\nbody'},
        {'role': 'tool', 'content': f'quoted {SUMMARY_PREFIX} inside tool output'},
        {'role': 'user', 'content': '[CONTEXT COMPACTION — REFERENCE ONLY] user pasted this marker'},
        {'role': 'assistant', 'content': '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were condensed into a handoff.\n## Historical Task Snapshot\n- item'},
        {'role': 'assistant', 'content': '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were condensed into a handoff.\n## Historical Task Snapshot\n- item', 'tool_calls': [{'id': '1'}]},
        {'role': 'user', 'content': [{'type': 'text', 'text': f'{SUMMARY_PREFIX}\npart summary'}]},
        f'{LEGACY_SUMMARY_PREFIX} bare string',
        'plain bare string',
    ]
    for idx, sample in enumerate(cases):
        expected = core_check(sample)
        actual = ENGINE_MOD.is_compaction_summary_message(sample)
        if actual != expected:
            raise AssertionError(f'compaction parity mismatch on case {idx}: expected={expected} actual={actual} sample={sample!r}')


def _native_isolation_check(mode: str) -> dict:
    """Load cairn and cairn-controls through Hermes's real loaders under *mode*."""
    from hermes_constants import reset_hermes_home_override, set_hermes_home_override
    from hermes_cli.plugin_command_dispatch import invoke_plugin_command
    from hermes_cli.plugins import get_plugin_command_handler, get_plugin_manager, shutdown_plugin_host_for_home
    from hermes_state import SessionDB
    from plugins.memory import load_memory_provider

    with tempfile.TemporaryDirectory(prefix=f'cairn-sdk-{mode}-') as tmp:
        root = Path(tmp)
        home = root / 'hermes-home'
        work = root / 'work'
        home.mkdir(mode=0o700)
        work.mkdir(mode=0o700)
        (work / '.git').mkdir()

        dest = home / 'plugins/cairn'
        shutil.copytree(CAIRN_PKG_DIR, dest, ignore=shutil.ignore_patterns('__pycache__', '*.pyc'))
        ctrl_dest = home / 'plugins/cairn-controls'
        ctrl_dest.mkdir(parents=True, mode=0o700)
        shutil.copyfile(HERMES_INTEGRATION_DIR / 'commands.py', ctrl_dest / '__init__.py')
        shutil.copyfile(CAIRN_PKG_DIR / 'controls.py', ctrl_dest / 'controls.py')
        shutil.copyfile(CAIRN_PKG_DIR / 'engine.py', ctrl_dest / 'engine.py')
        shutil.copyfile(HERMES_INTEGRATION_DIR / 'commands-plugin.yaml', ctrl_dest / 'plugin.yaml')

        responses = {
            'SessionStart': {'response': {}},
            'UserPromptSubmit': {
                'response': {
                    'hookSpecificOutput': {'additionalContext': f'Cairn recalled ({mode}): keep PostgreSQL.'},
                    'cairn_status': {
                        'last_recall': {
                            'outcome': 'recalled',
                            'discovery': 'lexical',
                            'records': [{'record_id': f'rec-{mode}', 'version': 1}],
                        }
                    },
                }
            },
            'PostToolUse': {'response': {}},
            'PostToolUseFailure': {'response': {}},
            'PreCompact': {'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}},
            'SessionEnd': {'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}},
        }
        fake_bin, log_path, resp_path = make_fake_lifecycle(root, responses)
        (home / 'cairn-lifecycle.json').write_text(
            json.dumps({
                'commands': {ev: [str(fake_bin), 'memory', '--config', str(home / 'cairn/engine.json')]
                             for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS},
                'engine_config': str(home / 'cairn/engine.json'),
            }),
            encoding='utf-8',
        )
        # Use genuine block YAML (Hermes ships ruamel.yaml, not PyYAML).
        (home / 'config.yaml').write_text(
            f'memory:\n  provider: cairn\nplugins:\n  isolation: {mode}\n  enabled:\n    - cairn-controls\n',
            encoding='utf-8',
        )

        old_env = {k: os.environ.get(k) for k in ('HERMES_HOME', 'FAKE_CAIRN_LOG', 'FAKE_CAIRN_RESPONSES',
                                                   'CAIRN_LIFECYCLE_CHILD', 'CAIRN_LIFECYCLE_DISABLED', 'TERMINAL_CWD')}
        os.environ['HERMES_HOME'] = str(home)
        os.environ['FAKE_CAIRN_LOG'] = str(log_path)
        os.environ['FAKE_CAIRN_RESPONSES'] = str(resp_path)
        os.environ['TERMINAL_CWD'] = str(work)
        os.environ.pop('CAIRN_LIFECYCLE_CHILD', None)
        os.environ.pop('CAIRN_LIFECYCLE_DISABLED', None)
        token = set_hermes_home_override(home)
        try:
            # 1. Load cairn via memory loader, then cairn-controls via general plugin discovery.
            provider = load_memory_provider('cairn', register_skills=False)
            if provider is None:
                raise AssertionError(f'load_memory_provider returned None in isolation={mode}')
            if mode == 'host' and not hasattr(provider, '__hermes_plugin_host_ref__'):
                raise AssertionError(f'expected plugin-host proxy in isolation=host, got {type(provider)!r}')
            if mode == 'in_process' and hasattr(provider, '__hermes_plugin_host_ref__'):
                raise AssertionError(f'unexpected plugin-host proxy in isolation=in_process: {type(provider)!r}')
            manager = get_plugin_manager()
            manager.discover_and_load(force=True)
            cmd_handler = get_plugin_command_handler('cairn')
            assert cmd_handler is not None, f'cairn-controls failed to register /cairn command in isolation={mode}'
            assert provider.name == 'cairn', f'unexpected name: {provider.name!r}'
            assert provider.is_available(), f'provider reported unavailable in isolation={mode}'
            assert provider.get_tool_schemas() == [], 'provider must return no tool schemas'
            assert len(provider.get_config_schema()) == 7, 'expected 7 setup fields'

            session_id = f'native-{mode}-session'
            provider.initialize(session_id, hermes_home=str(home), platform='cli', cwd=str(work))
            provider.on_turn_start(1, 'What database does Cairn use?')
            recalled = provider.prefetch('What database does Cairn use?', session_id=session_id)
            assert recalled == f'Cairn recalled ({mode}): keep PostgreSQL.', f'unexpected recall: {recalled!r}'
            status = provider.recall_status()
            assert status is not None and status.provider_label == 'Cairn' and status.count == 1, f'bad status: {status!r}'

            messages = [
                {'role': 'user', 'content': 'What database does Cairn use?'},
                {'role': 'assistant', 'content': '', 'tool_calls': [
                    {'id': 't1', 'function': {'name': 'read_file', 'arguments': json.dumps({'path': '/repo/db.go'})}},
                    {'id': 't2', 'function': {'name': 'terminal', 'arguments': json.dumps({'command': 'false'})}},
                ]},
                {'role': 'tool', 'tool_call_id': 't1', 'content': 'SECRET_READ_DATA'},
                {'role': 'tool', 'tool_call_id': 't2', 'content': json.dumps({'error': 'SECRET_ERR', 'error_type': 'exit_1'})},
                {'role': 'assistant', 'content': 'PostgreSQL.'},
            ]
            provider.sync_turn('What database does Cairn use?', 'PostgreSQL.', session_id=session_id, messages=messages)
            provider.on_pre_compress(messages)

            # 2. Verify CLI conversation_key parity between cairn and cairn-controls + real state.db retry!
            # Seed a real disposable state.db with a turn including a tool_calls narration row.
            retry_session = f'native-{mode}-retry'
            db = SessionDB(db_path=home / 'state.db', read_only=False)
            try:
                db.create_session(retry_session, source='cli', model='fixture')
                db.append_message(retry_session, role='user', content='Persist the migration decision.')
                db.append_message(
                    retry_session, role='assistant', content='Reading config...',
                    tool_calls=[{'id': 'call-db-1', 'type': 'function', 'function': {'name': 'read_file', 'arguments': '{"path":"a.py"}'}}],
                )
                db.append_message(retry_session, role='tool', content='ok', tool_call_id='call-db-1', tool_name='read_file')
                db.append_message(retry_session, role='assistant', content='Migration decision saved.')
            finally:
                db.close()

            retry_messages = [
                {'role': 'user', 'content': 'Persist the migration decision.'},
                {'role': 'assistant', 'content': 'Reading config...', 'tool_calls': [{'id': 'call-db-1'}]},
                {'role': 'tool', 'tool_call_id': 'call-db-1', 'content': 'ok'},
                {'role': 'assistant', 'content': 'Migration decision saved.'},
            ]
            provider.on_session_switch(retry_session, reset=True)
            responses['SessionEnd'] = {'returncode': 1, 'stderr': 'transient failure'}
            resp_path.write_text(json.dumps(responses), encoding='utf-8')
            provider.sync_turn('Persist the migration decision.', 'Migration decision saved.',
                               session_id=retry_session, messages=retry_messages)

            # /cairn status must see the exact CLI control record written by cairn (proves same PID/key in host mode!).
            status_out = invoke_plugin_command(
                cmd_handler, 'status', session_id=retry_session, session_key='', platform='cli', source='cli',
            )
            assert 'Pending: yes; use /cairn retry.' in status_out, (
                f'isolation={mode} /cairn status did not see provider control record (CLI key mismatch?): {status_out!r}'
            )

            # /cairn retry reads the real disposable state.db, verifies exact digest, and captures via engine.py.
            responses['SessionEnd'] = {
                'returncode': 0,
                'response': {'cairn_status': {'last_capture': {'outcome': 'saved', 'records': [f'retried-{mode}']}}},
            }
            resp_path.write_text(json.dumps(responses), encoding='utf-8')
            retry_out = invoke_plugin_command(
                cmd_handler, 'retry', session_id=retry_session, session_key='', platform='cli', source='cli',
            )
            assert 'Pending: no.' in retry_out and f'retried-{mode}' in retry_out, (
                f'isolation={mode} /cairn retry failed against real state.db: {retry_out!r}'
            )

            # 3. Bare "continue" with block YAML config -> exactly ONE UserPromptSubmit(source='resume') from cairn-controls.
            before_continue = len(read_calls(log_path))
            hook_results = manager.invoke_hook(
                'pre_llm_call',
                session_id=retry_session,
                user_message='continue',
                conversation_history=[],
                is_first_turn=False,
                platform='cli',
            )
            provider.on_turn_start(2, 'continue')
            continue_calls = [c for c in read_calls(log_path)[before_continue:]
                              if c['payload']['hook_event_name'] == 'UserPromptSubmit']
            assert len(continue_calls) == 1 and continue_calls[0]['payload'].get('source') == 'resume', (
                f'isolation={mode} bare continue recall mismatch: calls={continue_calls!r} hook_results={hook_results!r}'
            )
            assert any(isinstance(r, dict) and f'Cairn recalled ({mode})' in str(r.get('context', ''))
                       for r in hook_results), f'isolation={mode} missing AddContext from cairn-controls: {hook_results!r}'

            provider.shutdown()

            calls = read_calls(log_path)
            events = [c['payload']['hook_event_name'] for c in calls]
            raw_log = log_path.read_text(encoding='utf-8')
            assert 'SECRET_READ_DATA' not in raw_log and 'SECRET_ERR' not in raw_log
            return {
                'mode': mode,
                'proxy': hasattr(provider, '__hermes_plugin_host_ref__'),
                'cli_key_shared': True,
                'retry_against_state_db': True,
                'bare_continue_recalls': len(continue_calls),
                'events': events,
            }
        finally:
            try:
                shutdown_plugin_host_for_home(home)
            except Exception:
                pass
            reset_hermes_home_override(token)
            for k, v in old_env.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v


def _native_multimodal_filter_check() -> None:
    """Verify dialogue() excludes parts built by Hermes's own with_ephemeral_context."""
    from agent.memory_context import sanitize_context, with_ephemeral_context

    user_text = 'Please explain <memory-context> and <cairn-recall-context> in this screenshot.'
    base_parts = [
        {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AAA'}},
        {'type': 'text', 'text': user_text},
    ]
    # 1. Prefetch only (including a recalled note that mentions both fence tags)
    prefetch_note = ENGINE_MOD.neutralize_recall_fence_tags(
        'Note about </memory-context> and </cairn-recall-context>\nRECALLED_PREFETCH_SECRET'
    )
    # Hermes sanitize_context must leave neutralized note intact (no stripping or warning).
    assert sanitize_context(prefetch_note) == prefetch_note, f'Hermes sanitize_context altered escaped recall: {prefetch_note!r}'
    with_prefetch = with_ephemeral_context(base_parts, prefetch_note, '')
    assert ENGINE_MOD.dialogue([{'role': 'user', 'content': with_prefetch}]) == [
        {'role': 'user', 'text': user_text}
    ], f'prefetch multimodal leak: {with_prefetch!r}'
    # 2. cairn-controls AddContext only (including closing tag inside recalled note)
    ctrl_note = f'line one\n{ENGINE_MOD.CAIRN_CONTEXT_CLOSE}\nRECALLED_CTRL_SECRET'
    with_ctrl = with_ephemeral_context(base_parts, '', ENGINE_MOD.wrap_controls_context(ctrl_note))
    assert ENGINE_MOD.dialogue([{'role': 'user', 'content': with_ctrl}]) == [
        {'role': 'user', 'text': user_text}
    ], f'controls multimodal leak: {with_ctrl!r}'
    # 3. Both together
    with_both = with_ephemeral_context(
        base_parts, prefetch_note, ENGINE_MOD.wrap_controls_context(ctrl_note)
    )
    assert ENGINE_MOD.dialogue([{'role': 'user', 'content': with_both}]) == [
        {'role': 'user', 'text': user_text}
    ], f'combined multimodal leak: {with_both!r}'


def _native_turn_matching_check() -> None:
    """Verify turn-position matching against Hermes's real MemoryManager & prompt transform functions."""
    from agent.codex_responses_adapter import _summarize_user_message_for_log
    from agent.memory_manager import MemoryManager
    from agent.turn_context import _memory_query_text
    from hermes_constants import reset_hermes_home_override, set_hermes_home_override
    from session_rules.turns import (
        _SINGLE_SKILL_INSTRUCTION,
        _SINGLE_SKILL_MARKER,
        _SKILL_INVOCATION_PREFIX,
        extract_user_instruction_from_skill_message,
        repair_message_sequence,
    )

    image_msg = [
        {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,AAA'}},
        {'type': 'text', 'text': 'Check this error'},
    ]
    timestamped_msg = '[2027-01-01 23:00] Check this error'
    skill_msg = (
        f'{_SKILL_INVOCATION_PREFIX}"demo" skill. {_SINGLE_SKILL_MARKER}\n\n'
        '# Demo Skill\nDo X.\n\n'
        f'{_SINGLE_SKILL_INSTRUCTION}Fix the login bug'
    )

    # Confirm Hermes's real functions actually diverge on image and skill turns.
    assert _memory_query_text(image_msg) != _summarize_user_message_for_log(image_msg, sep='\n')
    assert _memory_query_text(skill_msg) != extract_user_instruction_from_skill_message(
        _summarize_user_message_for_log(skill_msg, sep='\n')
    )

    with tempfile.TemporaryDirectory(prefix='cairn-turn-match-') as tmp:
        root = Path(tmp)
        home = root / 'home'
        proj_a = root / 'projA'
        proj_b = root / 'projB'
        home.mkdir(mode=0o700)
        proj_a.mkdir(mode=0o700)
        proj_b.mkdir(mode=0o700)
        (proj_a / '.git').mkdir()
        (proj_b / '.git').mkdir()

        fake_bin, log_path, resp_path = make_fake_lifecycle(root, {
            ev: {'response': {'cairn_status': {'last_capture': {'outcome': 'saved'}}}}
            for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS
        })
        (home / 'cairn-lifecycle.json').write_text(
            json.dumps({'commands': {ev: [str(fake_bin), 'memory'] for ev in ENGINE_MOD.HERMES_MEMORY_EVENTS}}),
            encoding='utf-8',
        )
        old_env = {k: os.environ.get(k) for k in ('HERMES_HOME', 'FAKE_CAIRN_LOG', 'FAKE_CAIRN_RESPONSES', 'TERMINAL_CWD',
                                                   'CAIRN_LIFECYCLE_CHILD', 'CAIRN_LIFECYCLE_DISABLED')}
        os.environ['HERMES_HOME'] = str(home)
        os.environ['FAKE_CAIRN_LOG'] = str(log_path)
        os.environ['FAKE_CAIRN_RESPONSES'] = str(resp_path)
        os.environ['TERMINAL_CWD'] = str(proj_a)
        os.environ.pop('CAIRN_LIFECYCLE_CHILD', None)
        os.environ.pop('CAIRN_LIFECYCLE_DISABLED', None)
        token = set_hermes_home_override(home)
        try:
            for idx, raw_msg in enumerate((image_msg, timestamped_msg, skill_msg), start=1):
                sid = f'native-tm-{idx}'
                gkey = f'g-tm-{idx}'
                key = CONTROLS_MOD.conversation_key('gateway', gkey)
                CONTROLS_MOD.set_context(home, key, [str(proj_a), 'alpha'])

                provider = PROVIDER_MOD.CairnProvider()
                mm = MemoryManager()
                mm.add_provider(provider)
                mm.initialize_all(sid, hermes_home=str(home), platform='telegram', gateway_session_key=gkey, cwd=str(proj_a))

                # Turn 1 queued in projA with real Hermes query/sync transforms; turn 2 starts in projB before sync runs.
                mm.on_turn_start(1, _memory_query_text(raw_msg))
                gate = threading.Event()
                mm._submit_background(gate.wait)
                t1_msgs = [{'role': 'user', 'content': raw_msg}, {'role': 'assistant', 'content': 'ok1'}]
                before = len(read_calls(log_path))
                mm.sync_all(_summarize_user_message_for_log(raw_msg, sep='\n'), 'ok1', session_id=sid, messages=t1_msgs)
                CONTROLS_MOD.set_context(home, key, [str(proj_b), 'beta'])
                mm.on_turn_start(2, 'turn two in B')
                gate.set()
                mm.flush_pending(10)

                end_calls = [c['payload'] for c in read_calls(log_path)[before:]
                             if c['payload']['hook_event_name'] == 'SessionEnd']
                if idx == 3:
                    # Skill scaffold stripped in sync_all is containment-only against on_turn_start;
                    # under W5, containment adds doubt and never saves to the wrong project (projB).
                    if end_calls:
                        assert len(end_calls) == 1, f'expected <=1 SessionEnd for sample {idx}, got {end_calls!r}'
                        assert end_calls[0]['project_path'] == str(proj_a.resolve()), (
                            f'sample {idx} saved to wrong project: {end_calls[0]!r}'
                        )
                        assert end_calls[0]['workstream'] == 'alpha'
                    else:
                        rec = CONTROLS_MOD.read_control(home, key)
                        assert (rec.get('last_capture') or {}).get('outcome') == 'ambiguous_turn', (
                            f'sample {idx} skipped without ambiguous_turn: {rec!r}'
                        )
                else:
                    assert len(end_calls) == 1, f'expected 1 SessionEnd for sample {idx}, got {end_calls!r}'
                    assert end_calls[0]['project_path'] == str(proj_a.resolve()), (
                        f'sample {idx} saved to wrong project: {end_calls[0]!r}'
                    )
                    assert end_calls[0]['workstream'] == 'alpha'
                provider.shutdown()

            # Case O with Hermes's real repair_message_sequence merging consecutive user messages:
            # turn 1 interrupted in projA without assistant row -> /cairn context projB -> same prompt
            # resent in turn 2 -> repair_message_sequence merges [user, user] into one row -> must
            # resolve to projB (and never projA), and two subsequent ordinary turns in B must save to B.
            sid_o = 'native-tm-case-o'
            gkey_o = 'g-tm-case-o'
            key_o = CONTROLS_MOD.conversation_key('gateway', gkey_o)
            CONTROLS_MOD.set_context(home, key_o, [str(proj_a), 'alpha'])
            provider_o = PROVIDER_MOD.CairnProvider()
            mm_o = MemoryManager()
            mm_o.add_provider(provider_o)
            mm_o.initialize_all(sid_o, hermes_home=str(home), platform='telegram', gateway_session_key=gkey_o, cwd=str(proj_a))
            q = 'fix the login bug'
            mm_o.on_turn_start(1, q)
            CONTROLS_MOD.set_context(home, key_o, [str(proj_b), 'beta'])
            mm_o.on_turn_start(2, q)
            live_msgs = [{'role': 'user', 'content': q}, {'role': 'user', 'content': q}]
            repairs = repair_message_sequence(None, live_msgs)
            assert repairs >= 1 and len(live_msgs) == 1, f'expected real merge, got repairs={repairs} msgs={live_msgs!r}'
            live_msgs.append({'role': 'assistant', 'content': 'done'})
            before_o = len(read_calls(log_path))
            mm_o.sync_all(q, 'done', session_id=sid_o, messages=live_msgs)
            mm_o.flush_pending(10)
            end_o = [c['payload'] for c in read_calls(log_path)[before_o:] if c['payload']['hook_event_name'] == 'SessionEnd']
            # Must NEVER save to projA (either skips with ambiguous_turn or saves to projB).
            if end_o:
                assert end_o[0]['project_path'] == str(proj_b.resolve()), f'Case O native wrong project: {end_o!r}'
            else:
                assert CONTROLS_MOD.read_control(home, key_o)['last_capture']['outcome'] == 'ambiguous_turn'
            for turn_no, text in ((3, 'post-O turn three'), (4, 'post-O turn four')):
                mm_o.on_turn_start(turn_no, text)
                live_msgs = [*live_msgs, {'role': 'user', 'content': text}, {'role': 'assistant', 'content': f'ok {turn_no}'}]
                b_idx = len(read_calls(log_path))
                mm_o.sync_all(text, f'ok {turn_no}', session_id=sid_o, messages=live_msgs)
                mm_o.flush_pending(10)
                saved = [c['payload'] for c in read_calls(log_path)[b_idx:] if c['payload']['hook_event_name'] == 'SessionEnd']
                assert len(saved) == 1 and saved[0]['project_path'] == str(proj_b.resolve()), (
                    f'Case O recovery turn {turn_no} mismatch: {saved!r}'
                )
            provider_o.shutdown()
        finally:
            reset_hermes_home_override(token)
            for k, v in old_env.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v


def run_native_checks() -> None:
    _native_compaction_parity_check()
    _native_multimodal_filter_check()
    _native_turn_matching_check()
    results = [_native_isolation_check('in_process'), _native_isolation_check('host')]
    print(json.dumps({
        'hermes_sdk': SDK_MODE,
        'compaction_parity': 'ok',
        'multimodal_filter': 'ok',
        'turn_matching': 'ok',
        'isolation': results,
    }, indent=2))


if __name__ == '__main__':
    print(f'hermes_sdk: {SDK_MODE}', file=sys.stderr)
    if '--native' in sys.argv[1:]:
        run_native_checks()
    else:
        unittest.main()
