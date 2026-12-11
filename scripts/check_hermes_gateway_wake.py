"""Exercise the installed Hermes plugin registry and messaging FIFO in a fresh fixture profile.

Run this script with Hermes's installed Python (and its checkout on PYTHONPATH).
Two unconnected native adapters submit local fixture messages. No provider runs.
"""
import asyncio
import importlib.util
import json
import os
from pathlib import Path
import socket
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def rpc(method, **params):
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(4)
        conn.connect(f'/tmp/cairn-hermes-{os.getpid()}.sock')
        conn.sendall(json.dumps(dict(id=1, method=method, params=params)).encode() + b'\n')
        return json.loads(conn.makefile('rb').readline())


async def exercise(home):
    from gateway import run as gateway_run
    from gateway.config import GatewayConfig, Platform
    from gateway.platforms.base import PlatformConfig
    from gateway.platforms.event import MessageEvent
    from gateway.run import GatewayRunner
    from gateway.session_authority import initialize_session_authority
    from gateway.session_context import scoped_session_key
    from gateway.session_envelope import restore_native
    from gateway.session_ingress_context import native_callback, register_transport_home
    from hermes_cli.plugins import PluginContext, PluginManager, PluginManifest
    from plugins.platforms.signal.adapter import SignalAdapter
    from plugins.platforms.telegram.adapter import TelegramAdapter

    if expected_root := os.environ.get('CAIRN_HERMES_ROOT'):
        assert Path(gateway_run.__file__).resolve().is_relative_to(Path(expected_root).resolve())

    (home / 'config.yaml').write_text(json.dumps({'plugins': {'entries': {
        'cairn-coordination': {'allow_gateway_injection': True}}}}))
    hook = home / 'hook.py'
    hook.write_text("import sys,json,pathlib\np=json.load(sys.stdin)\n"
                    "with pathlib.Path(__file__).with_suffix('.jsonl').open('a') as f: print(json.dumps(p),file=f)\n"
                    "print('{}')\n")
    (home / 'cairn-coordination.json').write_text(json.dumps({'commands': {
        event: [sys.executable, str(hook)] for event in ('TurnStart', 'TurnEnd', 'SessionEnd')}}))
    spec = importlib.util.spec_from_file_location('coordination', ROOT / 'integrations/hermes/coordination.py')
    plugin = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(plugin)
    runner = GatewayRunner(GatewayConfig(sessions_dir=home / 'sessions'))
    runner._running = True
    runner._gateway_loop = asyncio.get_running_loop()
    authority = await initialize_session_authority(runner, profile_id='default', instance_id='isolated-gateway')
    # Keep model execution stopped. Actual admission, durable FIFO and provenance checks still run.
    authority._schedule = lambda ref: None
    settings = PlatformConfig(enabled=True, typing_indicator=False)
    adapters = {Platform.TELEGRAM: TelegramAdapter(settings), Platform.SIGNAL: SignalAdapter(settings)}
    runner.adapters = adapters
    for adapter in adapters.values():
        runner._wire_adapter_handlers(adapter)
    register_transport_home(runner, None, home)
    manager = PluginManager(owner_home=home)
    ctx = PluginContext(PluginManifest(name='cairn-coordination', key='cairn-coordination', source='user'), manager)
    plugin.register(ctx)
    async def request(method, **params):
        return await asyncio.to_thread(rpc, method, **params)
    async def wake(sid, client_id, text='Review your Cairn inbox', expected=None):
        return await request('session/queue_message', session_id=sid, expected_session_id=expected or sid,
                             client_id=client_id, text=text)
    routes, humans = [], []
    try:
        for i, (platform, adapter) in enumerate(adapters.items(), 1):
            source = adapter.build_source(chat_id=str(40+i), chat_type='dm', user_id=str(40+i))
            human = MessageEvent(text='fixture human input', source=source, message_id='human-' + str(i))
            with native_callback(runner, human, home):
                humans.append(await authority.admit_native(human))
            key = runner.session_store._generate_session_key(source)
            sid = runner.session_store.peek_session_id(key)
            assert plugin.gateway_binding(ctx, sid, platform.value) is None
            with scoped_session_key(key):
                assert plugin.gateway_binding(ctx, sid, platform.value) == key
                manager.invoke_hook('pre_llm_call', session_id=sid, turn_id='human', platform=platform.value)
                manager.invoke_hook('post_llm_call', session_id=sid, turn_id='human', platform=platform.value)
            routes.append((key, sid))
        events = [json.loads(line)['hook_event_name'] for line in hook.with_suffix('.jsonl').read_text().splitlines()]
        assert events == ['TurnStart', 'TurnEnd'] * 2, events
        first, second = routes
        for i, (key, sid) in enumerate(routes):
            cid = f'wake-{i}'
            queued = await wake(sid, cid)
            assert queued['result']['queued'] and not queued['result']['started'], queued
            status = (await request('session/wake_status', client_id=cid))['result']
            assert status['status'] == 'pending' and status['target_session_id'] == sid, status
            record = authority.persistence.admissions.get(admission_id=status['admission_id'])
            assert record.target_session_id == sid and record.status == 'queued'
            assert record.principal_id == 'automation:' + key and restore_native(record.payload, runner).text == 'Review your Cairn inbox'
            assert 'result' in await wake(sid, cid)
            assert 'error' in await wake(sid, cid, text='different wake')
        assert 'error' in await wake(first[1], 'wrong-target', expected=second[1])
        assert 'error' in await wake(second[1], 'wake-0')
        assert 'error' in await wake('unknown-session', 'unknown-target')
        # A current chat binding still requires the connector's current user grant.
        os.environ['TELEGRAM_ALLOWED_USERS'] = '999'
        assert 'error' in await wake(first[1], 'disallowed-user')
        denied = (await request('session/wake_status', client_id='disallowed-user'))['result']
        assert denied['status'] == 'refused' and 'authorizes' in denied['reason']
        os.environ['TELEGRAM_ALLOWED_USERS'] = '41'
        # Claim the Telegram wake only after its human input leaves the head; cancel the Signal wake.
        admissions = authority.persistence.admissions
        statuses = [(await request('session/wake_status', client_id=f'wake-{i}'))['result'] for i in range(2)]
        admissions.cancel(epoch=authority.epoch, admission_id=humans[0].admission_id)
        claimed = admissions.claim(epoch=authority.epoch, session_id=first[1])
        assert claimed.admission_id == statuses[0]['admission_id']
        admissions.cancel(epoch=authority.epoch, admission_id=statuses[1]['admission_id'])
        consumed = (await request('session/wake_status', client_id='wake-0'))['result']
        cancelled = (await request('session/wake_status', client_id='wake-1'))['result']
        assert (consumed['status'], consumed['consumed_session_id']) == ('admitted', first[1])
        assert (cancelled['status'], cancelled['consumed_session_id']) == ('refused', None)
        # The real route reset changes the stored session even without a subsequent plugin hook.
        assert runner.session_store.reset_session(first[0]).session_id != first[1]
        assert 'error' in await wake(first[1], 'stale')
        assert (await request('session/wake_status', client_id='stale'))['result']['status'] == 'refused'
        (home / 'config.yaml').write_text('{}')
        assert 'error' in await wake(second[1], 'revoked')
        revoked = (await request('session/wake_status', client_id='revoked'))['result']
        assert revoked['status'] == 'refused' and 'denied' in revoked['reason']
        print('PASS native Telegram/Signal profile binding, independent FIFOs, replay, reset and consent revocation')
    finally:
        manager.unload('cairn-coordination')
        runner.session_store.close_all_db_handles()


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(prefix='cairn-hermes-gateway-') as td:
        home = Path(td)
        os.environ.update(HERMES_HOME=td, TELEGRAM_ALLOWED_USERS='41', SIGNAL_ALLOWED_USERS='42')
        asyncio.run(exercise(home))
