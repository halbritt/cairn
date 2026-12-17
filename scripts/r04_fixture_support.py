"""Shared Go-only (/2) staging and synthetic API fixture helpers for R-04 native hook checks."""
import hashlib
import http.server
import json
import math
import os
import re
from pathlib import Path
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import uuid

from stage_lifecycle_compatibility import GO_ONLY_SCHEMA, memory_absent

ROOT = Path(__file__).resolve().parents[1]


def encoded(obj):
    return json.dumps(obj, separators=(',', ':'), ensure_ascii=True).encode()


def write(path, raw, mode=0o600):
    path.write_bytes(raw)
    path.chmod(mode)


def overwrite_fixture(path, raw):
    mode = path.stat().st_mode & 0o777
    path.chmod(mode | 0o200)
    try:
        path.write_bytes(raw)
    finally:
        path.chmod(mode)


def pin(path):
    return dict(path=str(path), sha256=hashlib.sha256(Path(path).read_bytes()).hexdigest())


FIXTURE_API = b'''#!/usr/bin/python3
import json,sys,pathlib,time
args=sys.argv[1:]; index=1
if args[0]=='agent':
 while args[index].startswith('--'): index+=2
 op=args[index]
else: op=args[0]
body=sys.stdin.read(); request=json.loads(body or '{}') if args[0]=='agent' else {}
with pathlib.Path(__file__).with_suffix('.calls').open('a') as log: log.write(op+'\\n')
with pathlib.Path(__file__).with_suffix('.jsonl').open('a') as log: log.write(json.dumps(dict(operation=op,argv=args,input=body))+'\\n')
data={'status':'READY','destination':{'name':'hosted','allow_local':False},'selected':[],'index':[],'omitted':{}}
if op=='agent-register':
 data=dict(agent_id='33333333-3333-4333-8333-333333333333',execution_id='44444444-4444-4444-8444-444444444444',native_session_id=request['native_session_id'],display_name='agent-fixture',inbox='agent/fixture',context_revision=1,metadata=request['metadata'])
 pathlib.Path(__file__).with_suffix('.agent').write_text(json.dumps(data))
elif op in ('agent-context','agent-heartbeat'):
 data=json.loads(pathlib.Path(__file__).with_suffix('.agent').read_text())
 if op=='agent-context':
  data.update(metadata=request['metadata'],context_revision=request['expected_revision']+1)
  pathlib.Path(__file__).with_suffix('.agent').write_text(json.dumps(data))
elif op=='agent-leave': data={}
elif op in ('event-next','session-inbox-claim'): data={'delivery':None}
elif op=='session-inbox-pending': data={'requests':0,'notices':0,'responses':0}
elif op!='search':
 print(json.dumps({'ok':False,'status':'UNEXPECTED_FIXTURE_OPERATION'}));sys.exit(7)
print(json.dumps({'ok':True,'status':'OK','data':data}))
'''


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def successful_execs(trace):
    decoder = json.JSONDecoder()
    pending = {}
    for line in trace.splitlines():
        unfinished = re.match(r'^(\d+)\s+execve\(.* <unfinished \.\.\.>$', line)
        if unfinished:
            pid = unfinished[1]
            if pid in pending:
                raise AssertionError('Overlapping unfinished execve evidence')
            pending[pid] = line.removesuffix(' <unfinished ...>')
            continue
        resumed = re.match(r'^(\d+)\s+<\.\.\. execve resumed>(.*)$', line)
        if resumed:
            if resumed[1] not in pending:
                raise AssertionError('Resumed execve without its issued call')
            line = pending.pop(resumed[1]) + resumed[2]
        match = re.match(r'^(\d+)\s+execve\((.*)\)\s+= 0$', line)
        if match is None:
            continue
        path, end = decoder.raw_decode(match[2])
        argv, _ = decoder.raw_decode(match[2][end + 2:])
        yield dict(pid=match[1], path=path, argv=argv)
    if pending:
        raise AssertionError('Unfinished execve evidence')


def wait_for(action, description, timeout=30):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = action()
        if value:
            return value
        time.sleep(0.05)
    raise AssertionError('Timed out: ' + description)


def native_api_fixture(path):
    """Synthetic CLI transport with separate identities for native sessions."""
    path.chmod(0o700)
    path.write_text('''#!/usr/bin/python3
import fcntl,json,pathlib,sys,uuid
p=pathlib.Path(__file__);args=sys.argv[1:];i=1
if args[0]=='agent':
 while args[i].startswith('--'): i+=2
 op=args[i]
else:op=args[0]
raw=sys.stdin.read();r=json.loads(raw or '{}') if args[0]=='agent' else {}
with p.with_suffix('.lock').open('a') as lock:
 fcntl.flock(lock,fcntl.LOCK_EX)
 with p.with_suffix('.calls').open('a') as log:log.write(op+'\\n')
 with p.with_suffix('.jsonl').open('a') as log:log.write(json.dumps(dict(operation=op,argv=args,input=raw))+'\\n')
 store=p.with_suffix('.agents');db=json.loads(store.read_text()) if store.exists() else {'agents':{},'replies':{}}
 request=r.get('request_id');data=None
 if request in db['replies']:data=db['replies'][request]
 elif op=='agent-register':
  native=r['native_session_id'];agent=str(uuid.uuid5(uuid.NAMESPACE_URL,'r04-native:'+native))
  data=dict(agent_id=agent,execution_id=str(uuid.uuid5(uuid.NAMESPACE_URL,request)),native_session_id=native,
            display_name='agent-native-fixture',inbox='agent/'+agent,context_revision=1,metadata=r['metadata'],stopped=False)
  db['agents'][agent]=data
 elif op in ('agent-context','agent-heartbeat','agent-leave'):
  owner=r.get('session',r);data=db['agents'][owner['agent_id']]
  assert data['execution_id']==owner['execution_id'], 'fixture stale execution'
  if op=='agent-context':
   assert data['context_revision']==r['expected_revision'], 'fixture stale context'
   data.update(metadata=r['metadata'],context_revision=r['expected_revision']+1)
  if op=='agent-leave':data['stopped']=True
 elif op=='agent-directory':data=dict(agents=[db['agents'][r['agent_id']]] if r['agent_id'] in db['agents'] else [])
 elif op in ('event-next','session-inbox-claim'):data={'delivery':None}
 elif op=='session-inbox-pending':data={'requests':0,'notices':0,'responses':0}
 elif op=='search':data={'status':'READY','destination':{'name':'hosted','allow_local':False},'selected':[],'index':[],'omitted':{}}
 else:raise AssertionError('Unexpected native fixture operation: '+op)
 if request:db['replies'][request]=data
 store.write_text(json.dumps(db))
 print(json.dumps({'ok':True,'status':'OK','data':data}))
''')
    path.chmod(0o500)


class InstalledTools:
    @classmethod
    def setUpClass(cls):
        cls.build = tempfile.TemporaryDirectory()
        cls.stager = Path(cls.build.name) / 'stager'
        cls.binary = Path(cls.build.name) / 'private-activation'
        for output, target in [(cls.stager, './cmd/cairn-stage-lifecycle'), (cls.binary, './cmd/cairn-lifecycle')]:
            subprocess.run(['go', 'build', '-buildvcs=false', '-o', str(output), target], cwd=ROOT, check=True)
            output.chmod(0o500)

    @classmethod
    def tearDownClass(cls):
        cls.build.cleanup()


class InstalledFixture:
    def __init__(self, root, binary, *, stager, harness='codex', enabled=True, coordination_only=False):
        self.root = root
        self.stager = stager
        self.coordination_only = coordination_only
        self.image_source = Path(binary)
        root.mkdir(mode=0o700)
        (root / '.git').mkdir()
        self.api = root / 'fixture-api'
        write(self.api, FIXTURE_API, 0o500)
        self.binding = root / 'binding.json'
        common = dict(harness=harness, cairn=str(self.api), socket=str(root / 'unused.sock'),
                      token_file=str(root / 'unread-token'), repo='fixture', inbox_recall_binding=str(self.binding))
        self.memory = dict(common, state_dir=str(root / 'memory-state'), recall_mode='agent_tools',
                           context_bytes=9500, recall_observations=False)
        self.coord = dict(common, state_dir=str(root / 'coordination-state'), native_delivery=True, binding='fixture')
        self.install_root = root / 'release'
        self.install_root.mkdir(mode=0o700)
        self.package = root / 'package'
        self.package.mkdir(mode=0o700)
        self.installer = self.package / 'installer.py'
        shutil.copyfile(ROOT / 'scripts/stage_lifecycle_compatibility.py', self.installer)
        shutil.copyfile(ROOT / 'scripts/coordination_config.py', self.package / 'coordination_config.py')
        self.selected = None
        self.next_enabled = False if coordination_only else enabled
        self.publish_configuration()

    def env(self):
        return {k: v for k, v in os.environ.items()
                if not k.startswith('CAIRN_') and k not in ('CODEX_HOME', 'CLAUDE_CONFIG_DIR')}

    def api_calls(self):
        path = self.api.with_suffix('.jsonl')
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def configuration_plan(self, *, enabled=None):
        if enabled is not None:
            self.next_enabled = enabled
        identity = str(uuid.uuid4())
        final = self.install_root / 'generations' / ('selection-' + identity)
        inputs = self.package / identity
        inputs.mkdir(mode=0o700)
        profiles = [('coordination', self.coord)] if self.coordination_only else [('memory', self.memory), ('coordination', self.coord)]
        for role, config in profiles:
            if self.coordination_only:
                config.pop('inbox_recall_binding', None)
            else:
                config['inbox_recall_binding'] = str(final / 'binding.json')
            path = inputs / (role + '.json')
            write(path, encoded(config), 0o600)
        plan = dict(id=identity, enabled=self.next_enabled, receipt_schema=GO_ONLY_SCHEMA,
                    source_revision='r04-go-only-fixture', binary=pin(self.image_source),
                    memory_config={'absent': True} if self.coordination_only else pin(inputs / 'memory.json'),
                    coordination_configs=[pin(inputs / 'coordination.json')], shell='/bin/sh')
        if self.coordination_only or not self.next_enabled:
            plan['profile_mode'] = 'unbound'
        else:
            plan['profile_mode'] = 'bound'
        return plan

    def publish_configuration(self, *, enabled=None):
        plan = self.configuration_plan(enabled=enabled)
        self.plan = plan
        res = subprocess.run([sys.executable, '-I', '-S', '-B', str(self.installer), '--stager', str(self.stager),
                              'stage', '--root', str(self.install_root)],
                             input=encoded(plan), capture_output=True, cwd=self.root, timeout=40)
        if res.returncode != 0:
            raise AssertionError('R04 stage failed: ' + res.stderr.decode(errors='replace'))
        self.installed = json.loads(res.stdout)
        self.selected = self.installed['selection']
        final = self.install_root / 'generations' / ('selection-' + plan['id'])
        self.memory_path, self.coord_path = final / 'memory.json', final / 'coordination-0.json'
        self.binding, self.receipt_path = final / 'binding.json', final / 'receipt.json'
        self.receipt = json.loads(self.receipt_path.read_bytes())
        self.receipt_sha = self.installed['receipt']['sha256']
        self.binary = Path(self.receipt['binary']['path'])
        self.launch_root = self.install_root / 'launch'


class HookFixture(InstalledFixture):
    def publish_configuration(self, **kwargs):
        self.account = self.root / 'account with spaces'
        self.account.mkdir(mode=0o700, exist_ok=True)
        for config in (self.memory, self.coord):
            config['config_home'] = str(self.account)
        super().publish_configuration(**kwargs)

    def env(self):
        variable = 'CODEX_HOME' if self.memory['harness'] == 'codex' else 'CLAUDE_CONFIG_DIR'
        return dict(super().env(), **{variable: str(self.account)})


class UnboundFixture(HookFixture):
    def configuration_plan(self, **kwargs):
        plan = super().configuration_plan(**kwargs)
        plan.update(profile_mode='unbound', enabled=False)
        for config, selected in [(self.memory, plan['memory_config']), (self.coord, plan['coordination_configs'][0])]:
            if memory_absent(selected):
                continue
            config['inbox_recall_binding'] = None
            raw = (json.dumps(dict(config, opaque=['café', 900719925474099312345]), indent=2) + '\n').encode()
            write(Path(selected['path']), raw, 0o600)
            selected['sha256'] = hashlib.sha256(raw).hexdigest()
        return plan


class R04HostWiringTests(InstalledTools, unittest.TestCase):
    def fixture(self, name, harness='opencode', bound=False, coordination_only=False):
        cls = HookFixture if bound else UnboundFixture
        f = cls(self.root / name, self.binary, stager=self.stager, harness=harness,
                enabled=bound, coordination_only=coordination_only)
        f.renderer = f.package / 'stage_lifecycle_hooks.py'
        shutil.copyfile(ROOT / 'scripts/stage_lifecycle_hooks.py', f.renderer)
        shutil.copyfile(ROOT / 'scripts/stage_lifecycle_compatibility.py', f.package / 'stage_lifecycle_compatibility.py')
        f.settings = f.account / ('hooks.json' if harness == 'codex' else 'settings.json')
        write(f.settings, b'{"unrelated":{"keep":true},"python":"unused","script":"unused","engine_config":"unused"}\n')
        f.hook_root = f.root / 'hook-generations'
        f.hook_root.mkdir(mode=0o700)
        f.hook_plan = dict(id=str(uuid.uuid4()), selection=f.selected, harness=harness, account_home=str(f.account),
                           settings=pin(f.settings), coordination_index=0, replace_commands=dict(memory=[], coordination=[]))
        if harness == 'opencode':
            f.coord_settings = f.account / 'cairn-coordination.json'
            write(f.coord_settings, b'{"unrelated":"coordination","python":"unused","script":"unused","config":"unused"}\n')
            plugins = {}
            for role, pname in [('memory', 'lifecycle'), ('coordination', 'coordination')]:
                # One plugin file serves both roles; each staged copy selects its role by name.
                target = f.package / (pname + '.js')
                shutil.copyfile(ROOT / 'integrations/opencode/plugin.js', target)
                target.chmod(0o600)
                plugins[role] = pin(target)
            f.hook_plan.update(coordination_settings=pin(f.coord_settings), plugins=plugins)
        return f

    def stage(self, f, plan=None):
        return subprocess.run([sys.executable, '-I', '-S', '-B', str(f.renderer), '--stager', str(f.stager),
                               '--root', str(f.hook_root)], input=encoded(plan or f.hook_plan),
                              capture_output=True, timeout=40, cwd=f.root, env=f.env())

    def selected(self, f, plan=None):
        result = self.stage(f, plan)
        self.assertEqual((result.returncode, result.stderr), (0, b''), result.stdout)
        selected = json.loads(result.stdout)
        directory = Path(selected['selection']['path']).parent
        for path in directory.iterdir():
            if path.is_file():
                self.assertEqual(path.stat().st_mode & 0o777, 0o400)
        settings = json.loads(Path(selected['settings']['path']).read_bytes())
        record = json.loads((directory / 'hook-selection.json').read_bytes())
        return selected, settings, record

    def recall_api(self, f):
        token = f.root / 'recall-token'
        socket = f.root / 'recall.sock'
        write(token, b'r04-synthetic-token', 0o600)
        for config in (f.memory, f.coord):
            config.update(socket=str(socket), token_file=str(token))
        f.publish_configuration()
        f.hook_plan['selection'] = f.selected
        calls = []

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                operation = self.path.removeprefix('/v1/')
                authorization = self.headers.get('Authorization')
                calls.append((operation, authorization))
                if authorization != 'Bearer r04-synthetic-token':
                    self.send_error(401)
                    return
                if operation == 'version':
                    data = dict(preview_capabilities=dict(schema='cairn.preview-capabilities/1', entities_omitted=True))
                elif operation == 'index':
                    data = dict(package=dict(receipt_id='11111111-1111-4111-8111-111111111111', nonce='',
                                             seal='blake3:' + 'a' * 64,
                                             semantic=dict(schema='cairn.semantic/17', mode='index', status='READY',
                                                           scope=request['scope'], purpose='context',
                                                           destination=dict(name='hosted', allow_local=False),
                                                           query='sha256:fixture-query', available_tokens=32000,
                                                           selected=[], omitted={}, index=[])),
                                handles=[], expires_at='2030-01-01T00:00:00Z', credits_remaining=4, bytes_remaining=24000)
                else:
                    self.send_error(400)
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(encoded(dict(schema='cairn.response/1', ok=True, status='OK', data=data)))

        class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

        server = Server(str(socket), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()

        def close():
            server.shutdown()
            server.server_close()
            thread.join()

        self.addCleanup(close)
        return calls


class OpenCodeAmbientTests(unittest.TestCase):
    def files(self):
        directory = Path(self.f.memory['state_dir'])
        return {p.name: dict(mode=p.stat().st_mode & 0o777, raw=p.read_bytes().decode())
                for p in sorted(directory.iterdir())} if directory.exists() else {}

    def measurement(self, value):
        self.assertIn(type(value), (int, float))
        self.assertTrue(math.isfinite(value))
        self.assertGreaterEqual(value, 0)
