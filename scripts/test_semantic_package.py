"""Package boundary tests. The small C process is a process fixture, not a model."""
import hashlib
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

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location('semantic_package', Path(__file__).with_name('semantic_package.py'))
package = importlib.util.module_from_spec(spec)
spec.loader.exec_module(package)


class PackageTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # The process fixture has the same bytes for every test: compile it once
        # and give each test its own copy (same mode) in its own build directory.
        fixture = tempfile.TemporaryDirectory()
        cls.addClassCleanup(fixture.cleanup)
        code = Path(fixture.name) / 'fixture.c'
        code.write_text('#include <stdio.h>\n#include <stdlib.h>\nint main(int n,char **a) {'
                        'for(int i=0;i<n;i++) puts(a[i]);'
                        'puts(getenv("HOME")); puts(getenv("ORT_DISABLE_TELEMETRY"));'
                        'puts(getenv("OPENBLAS_NUM_THREADS"));'
                        'return getenv("UNEXPECTED_INHERITED") ? 9 : 0;}\n')
        cls.fixture_binary = Path(fixture.name) / 'cairn-semantic-rank'
        subprocess.run(['/usr/bin/gcc', str(code), '-o', str(cls.fixture_binary)], check=True)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.cleanup)
        self.root = Path(self.temp.name)
        self.source = self.root / 'source'
        for crate in package.CRATES:
            directory = self.source / 'rust' / crate
            directory.mkdir(parents=True)
            (directory / 'Cargo.toml').write_text('fixture ' + crate)
            (directory / 'Cargo.lock').write_text('locked fixture')
            (directory / 'src.rs').write_text('fixture source')
        self.build = self.root / 'build'
        self.build.mkdir()
        shutil.copy(self.fixture_binary, self.build / 'cairn-semantic-rank')
        shutil.copyfile(self.build / 'cairn-semantic-rank', self.build / 'cairn-semantic-embed')
        binaries = {mode: package.file_record(package.regular_bytes(self.build / ('cairn-semantic-' + mode)), True)
                    for mode in ('rank', 'embed')}
        self.receipt = {'schema': 'cairn.semantic-build/1', 'target': package.TARGET,
                        'source_inputs': package.records(package.source_files(self.source)),
                        'binaries': binaries, 'logs': {}, 'fixture': True}
        (self.build / 'build.json').write_bytes(package.canonical(self.receipt))
        self.model = self.root / 'model'
        self.model.mkdir()
        self.provenance = {}
        for name in package.MODELS:
            data = ('process fixture ' + name).encode()
            (self.model / name).write_bytes(data)
            self.provenance[name] = {'source': 'test process fixture', 'sha256': package.digest(data)}
        self.libraries = {}
        for role in package.LIBRARIES:
            path = self.root / role
            shutil.copyfile(self.build / 'cairn-semantic-rank', path)
            self.libraries[role] = str(path)
            self.provenance[role] = {'source': 'test ELF fixture', 'sha256': package.digest(path.read_bytes())}
        self.destination = self.root / 'stage'
        self.destination.mkdir(mode=0o700)

    def cleanup(self):
        for base, _, files in os.walk(self.temp.name):
            Path(base).chmod(0o700)
            for name in files:
                path = Path(base) / name
                if not path.is_symlink():
                    path.chmod(0o600)
        self.temp.cleanup()

    def stage(self, destination=None, abi=None):
        return package.stage(destination or self.destination, self.source, self.build,
                             self.model, self.libraries, self.provenance, abi)

    def test_separate_content_addresses_reuse_without_touching_selected_bytes(self):
        first = self.stage()
        selected = Path(first['launchers']['stream']['path'])
        before = (selected.stat().st_ino, selected.stat().st_mtime_ns, selected.read_bytes())
        self.assertEqual(first, self.stage())
        self.assertEqual(before, (selected.stat().st_ino, selected.stat().st_mtime_ns, selected.read_bytes()))
        manifest = package.read_json(first['manifest'])
        self.assertNotEqual(manifest['payload']['address'], manifest['launcher_set_address'])
        self.assertEqual(manifest['schema'], package.SCHEMA)
        self.assertEqual(manifest['derivations']['rank'], {'state': 'unobserved'})
        self.assertEqual(manifest['qualification']['state'], 'incomplete')

    def test_render_at_another_root_keeps_payload_and_changes_launcher_address(self):
        first = self.stage()
        other = self.root / 'another stage'
        other.mkdir(mode=0o700)
        second = self.stage(other)
        self.assertEqual(Path(first['payload']).name, Path(second['payload']).name)
        self.assertNotEqual(Path(first['launchers']['rank']['path']).parent.name,
                            Path(second['launchers']['rank']['path']).parent.name)

    def test_changed_immutable_file_refuses_without_repair(self):
        first = self.stage()
        selected = Path(first['payload']) / 'model/config.json'
        selected.chmod(0o644)
        selected.write_bytes(b'changed')
        selected.chmod(0o444)
        with self.assertRaisesRegex(package.IntegrityError, 'refusing repair'):
            self.stage()
        self.assertEqual(selected.read_bytes(), b'changed')

    def test_changed_launcher_refuses_without_repair(self):
        first = self.stage()
        selected = Path(first['launchers']['rank']['path'])
        selected.chmod(0o755)
        selected.write_bytes(b'changed launcher')
        selected.chmod(0o555)
        with self.assertRaisesRegex(package.IntegrityError, 'refusing repair'):
            self.stage()
        self.assertEqual(selected.read_bytes(), b'changed launcher')

    def test_missing_or_wrong_asset_provenance_leaves_destination_empty(self):
        self.provenance['config.json']['sha256'] = '0' * 64
        with self.assertRaisesRegex(package.IntegrityError, 'mismatched provenance'):
            self.stage()
        self.assertEqual(list(self.destination.iterdir()), [])
        (self.model / 'config.json').unlink()
        with self.assertRaises(FileNotFoundError):
            self.stage()

    def test_build_source_or_binary_changes_are_not_relabelled(self):
        (self.source / 'rust/semantic-rank/src.rs').write_text('new source')
        with self.assertRaisesRegex(package.IntegrityError, 'source differs'):
            self.stage()
        (self.source / 'rust/semantic-rank/src.rs').write_text('fixture source')
        (self.build / 'cairn-semantic-rank').write_bytes(b'different')
        with self.assertRaisesRegex(package.IntegrityError, 'binary differs'):
            self.stage()

    def stage_command(self, destination=None):
        provenance = self.root / 'provenance.json'
        provenance.write_text(json.dumps(self.provenance))
        command = [sys.executable, '-I', '-B', str(Path(__file__).with_name('semantic_package.py')), 'stage',
                   '--destination', str(destination or self.destination), '--source-root', str(self.source),
                   '--build', str(self.build), '--model-dir', str(self.model), '--provenance', str(provenance)]
        for role, path in self.libraries.items():
            command += ['--' + role, path]
        return subprocess.run(command, capture_output=True, text=True)

    def test_command_exit_status_separates_integrity_from_other_refusals(self):
        self.provenance['config.json']['sha256'] = '0' * 64
        result = self.stage_command()
        self.assertEqual(result.returncode, package.EXIT_INTEGRITY, result.stderr)
        self.assertEqual(result.stderr, 'semantic package integrity check failed: '
                                        'missing or mismatched provenance: config.json\n')
        self.provenance['config.json']['sha256'] = package.digest((self.model / 'config.json').read_bytes())
        shared = self.root / 'shared'
        shared.mkdir(mode=0o755)
        result = self.stage_command(shared)
        self.assertEqual(result.returncode, package.EXIT_REFUSED, result.stderr)
        self.assertEqual(result.stderr, 'semantic package refused: '
                                        'destination must be an existing owned 0700 directory\n')

    def test_command_exit_status_names_an_identity_change(self):
        argv = ['semantic_package.py', 'stage', '--destination', str(self.destination),
                '--source-root', str(self.source), '--build', str(self.build), '--model-dir', str(self.model),
                '--provenance', str(self.root / 'unused.json'), '--activate']
        for role, path in self.libraries.items():
            argv += ['--' + role, path]
        refusal = package.IdentityChangeRefused('refusing semantic cutover: fixture')
        with mock.patch.object(package, 'read_json', return_value={}), \
                mock.patch.object(package, 'stage', side_effect=refusal), \
                mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(sys, 'stderr', io.StringIO()) as stderr:
            with self.assertRaises(SystemExit) as stopped:
                package.main()
        self.assertEqual(stopped.exception.code, package.EXIT_IDENTITY_CHANGE)
        self.assertEqual(stderr.getvalue(), 'semantic package refused: refusing semantic cutover: fixture\n')
        self.assertEqual(len({package.EXIT_REFUSED, package.EXIT_INTEGRITY, package.EXIT_IDENTITY_CHANGE, 2}), 4)

    def test_existing_untagged_destination_and_symlink_are_refused(self):
        (self.destination / 'live-worker').write_bytes(b'do not touch')
        with self.assertRaisesRegex(package.PackageError, 'empty disposable'):
            self.stage()
        self.assertEqual((self.destination / 'live-worker').read_bytes(), b'do not touch')
        link = self.root / 'link'
        link.symlink_to(self.destination, target_is_directory=True)
        with self.assertRaisesRegex(package.PackageError, 'symlink'):
            self.stage(link)

    def test_launchers_use_fixed_environment_and_reject_extra_arguments_and_shadows(self):
        result = self.stage()
        for mode, item in result['launchers'].items():
            env = {key: value for key, value in os.environ.items()
                   if key not in ('LD_LIBRARY_PATH', 'LD_PRELOAD', 'LD_AUDIT')}
            env.update(HOME='/wrong-home', OPENBLAS_NUM_THREADS='999', UNEXPECTED_INHERITED='yes')
            p = subprocess.run([item['path']], env=env, capture_output=True, text=True)
            self.assertEqual(p.returncode, 0, p.stderr)
            self.assertTrue(p.stdout.endswith('/nonexistent\n1\n2\n'))
            self.assertEqual('--stream\n' in p.stdout, mode == 'stream')
            p = subprocess.run([item['path'], '--model-dir', '/wrong'], capture_output=True)
            self.assertNotEqual(p.returncode, 0)
            env['LD_LIBRARY_PATH'] = '/shadow'
            p = subprocess.run([item['path']], env=env, capture_output=True)
            self.assertNotEqual(p.returncode, 0)
            self.assertIn(b'loader override refused', p.stderr)

    def test_launcher_refuses_missing_and_mismatched_selected_files(self):
        env = {key: value for key, value in os.environ.items()
               if key not in ('LD_LIBRARY_PATH', 'LD_PRELOAD', 'LD_AUDIT')}
        result = self.stage()
        selected = Path(result['payload']) / 'native/ort'
        selected.chmod(0o644)
        selected.write_bytes(b'wrong library')
        selected.chmod(0o444)
        for item in result['launchers'].values():
            p = subprocess.run([item['path']], env=env, capture_output=True)
            self.assertEqual(p.returncode, 1)
            self.assertEqual(p.stdout, b'')
        selected.parent.chmod(0o755)
        selected.unlink()
        for item in result['launchers'].values():
            self.assertEqual(subprocess.run([item['path']], env=env, capture_output=True).returncode, 1)

    def test_host_abi_prerequisite_mismatch_refuses(self):
        prerequisite = self.root / 'abi.so'
        prerequisite.write_bytes(b'ABI fixture')
        with self.assertRaisesRegex(package.IntegrityError, 'ABI prerequisite digest differs'):
            self.stage(abi=[{'path': str(prerequisite), 'sha256': '0' * 64}])

    def test_host_abi_mode_is_observed_instead_of_using_payload_permissions(self):
        prerequisite = self.root / 'abi.so'
        prerequisite.write_bytes(b'ABI fixture')
        prerequisite.chmod(0o640)
        staged = self.stage(abi=[{'path': str(prerequisite), 'sha256': package.digest(prerequisite.read_bytes())}])
        observation = package.read_json(staged['manifest'])['requirements']['host_abi_prerequisites'][0]
        self.assertEqual(observation['observed_mode'], 0o640)
        self.assertNotIn('mode', observation)

    def test_omitted_abi_inventory_remains_named_unobserved(self):
        staged = self.stage()
        manifest = package.read_json(staged['manifest'])
        self.assertIsNone(manifest['requirements']['host_abi_prerequisites'])
        self.assertIsNone(manifest['payload']['host_abi_prerequisites'])
        self.assertIn('host_abi_prerequisites', manifest['qualification']['unobserved_observations'])

    def test_fifo_asset_refuses_without_waiting_for_a_writer(self):
        selected = self.model / 'config.json'
        selected.unlink()
        os.mkfifo(selected)
        with self.assertRaisesRegex(package.PackageError, 'not a regular file'):
            self.stage()

    def test_added_source_member_refuses_before_worker_start(self):
        staged = self.stage()
        root = Path(staged['payload']) / 'source/rust/semantic-backend'
        root.chmod(0o755)
        extra = root / 'unexpected.rs'
        extra.write_bytes(b'new unmanifested identity input')
        extra.chmod(0o444)
        root.chmod(0o555)
        env = {key: value for key, value in os.environ.items()
               if key not in ('LD_LIBRARY_PATH', 'LD_PRELOAD', 'LD_AUDIT')}
        result = subprocess.run([staged['launchers']['rank']['path']], env=env, capture_output=True)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, b'')
        with self.assertRaisesRegex(package.PackageError, 'refusing repair'):
            self.stage()

    def test_rust_installer_branch_does_not_touch_legacy_home(self):
        env = dict(os.environ, HOME=str(self.root / 'legacy-home'), CAIRN_HOME=str(self.root / 'legacy-cairn'))
        script = Path(__file__).with_name('install-semantic.sh')
        p = subprocess.run(['/bin/bash', str(script), '--stage-rust', '--help'], env=env, capture_output=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertFalse((self.root / 'legacy-home').exists())
        self.assertFalse((self.root / 'legacy-cairn').exists())

    def test_installer_without_rust_branch_refuses_retired_python_install(self):
        env = dict(os.environ, HOME=str(self.root / 'legacy-home'), CAIRN_HOME=str(self.root / 'legacy-cairn'))
        script = Path(__file__).with_name('install-semantic.sh')
        p = subprocess.run(['/bin/bash', str(script)], env=env, capture_output=True)
        self.assertEqual(p.returncode, 2)
        self.assertIn(b'Python semantic worker is retired', p.stderr)
        self.assertFalse((self.root / 'legacy-home').exists())
        self.assertFalse((self.root / 'legacy-cairn').exists())

    def test_verbose_cargo_build_script_lines_do_not_hide_binary_artifacts(self):
        # Actual first package build (2026-11-11) failed after compiling because
        # Cargo mixes -vv build-script text into its JSON output stream.
        text = ('[quote 1.0.47] cargo:rerun-if-changed=build.rs\n'
                '{"reason":"compiler-artifact","executable":"/tmp/worker"}\n'
                '[cc 1.2] exit status: 0\n{"reason":"build-finished","success":true}\n')
        self.assertEqual([r.get('executable') for r in package.cargo_messages(text)
                          if r['reason'] == 'compiler-artifact'], ['/tmp/worker'])
        with self.assertRaises(json.JSONDecodeError):
            package.cargo_messages('{malformed claimed JSON}\n')

    def test_stage_renders_rust_worker_configs_and_protects_active_index(self):
        qspec = importlib.util.spec_from_file_location('semantic_qualify', Path(__file__).with_name('semantic_qualify.py'))
        qualify = importlib.util.module_from_spec(qspec)
        sys.path.insert(0, str(Path(__file__).parent))
        try:
            qspec.loader.exec_module(qualify)
        finally:
            sys.path.pop(0)
        staged = self.stage()
        self.assertEqual(set(staged['configs']), {'rank', 'stream', 'embed'})
        embed_cfg = package.read_json(staged['configs']['embed']['path'])
        self.assertEqual(embed_cfg['mode'], 'embed')
        self.assertEqual(embed_cfg['executable'], str(Path(staged['payload']) / 'bin/cairn-semantic-embed'))
        with self.assertRaisesRegex(package.PackageError, 'unqualified'):
            qualify.activate_staged(package, self.destination, staged)
        manifest = package.read_json(staged['manifest'])
        manifest['derivations'] = {
            'rank': {'state': 'observed', 'identity': 'a' * 64, 'algorithm': 'bge-max-chunk/1'},
            'embed': {'state': 'observed', 'identity': 'b' * 64, 'algorithm': 'bge-original-passages/1', 'dimensions': 384},
        }
        manifest['configs'] = staged['configs']
        manifest['qualification']['state'] = 'qualified-rule-c'
        with package.stage_root(self.destination) as root:
            addr = package.digest(package.canonical(manifest))
            mroot = package.publish_tree(root / 'manifests', addr, {'manifest.json': package.canonical(manifest) + b'\n'})
        qualified = dict(staged, manifest=str(mroot / 'manifest.json'),
                         sha256=package.digest(package.canonical(manifest) + b'\n'), qualification='qualified-rule-c')
        with self.assertRaisesRegex(package.IdentityChangeRefused, 'existing index model_sha256'):
            qualify.activate_staged(package, self.destination, qualified, protect_model_sha256='c' * 64)
        activated = qualify.activate_staged(package, self.destination, qualified, protect_model_sha256='b' * 64)
        active_path = Path(activated['active_embed'])
        self.assertEqual(active_path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(package.read_json(active_path), embed_cfg)
        deactivated = qualify.deactivate_staged(package, self.destination)
        self.assertTrue(deactivated['deactivated'])
        self.assertFalse(active_path.exists())


class QualifyEmbedDeadlineTests(unittest.TestCase):
    """Qualification allows each case the API's exchange limit, not a shorter one."""

    def test_document_cases_get_the_indexer_document_limit(self):
        qspec = importlib.util.spec_from_file_location('semantic_qualify', Path(__file__).with_name('semantic_qualify.py'))
        qualify = importlib.util.module_from_spec(qspec)
        sys.path.insert(0, str(Path(__file__).parent))
        try:
            qspec.loader.exec_module(qualify)
            from semantic_fixture_cases import embedding_cases
        finally:
            sys.path.pop(0)
        identity = {'model_sha256': 'e' * 64, 'algorithm': 'bge-original-passages/1', 'dimensions': 384}
        unit = [1.0] + [0.0] * 383
        calls = []

        class Worker:
            def __init__(self, *_args, **_kwargs):
                pass

            def exchange(self, request, *, timeout=25):
                calls.append((request['operation'], request['id'], timeout))
                reply = {'id': request['id'], 'identity': identity}
                raw = request['text'].encode('utf-8')
                if request['operation'] == 'query':
                    reply.update(vector=unit, query_projection={
                        'method': 'original-prefix/1', 'truncated': False, 'original_tokens': 1,
                        'embedded_tokens': 1, 'prefix_bytes': len(raw),
                        'prefix_sha256': hashlib.sha256(raw).hexdigest()})
                elif request['operation'] == 'document':
                    if request['id'] == 'document-timing-dense':
                        if raw != b'?' * 65536:
                            raise AssertionError('timing probe must use 65,536 one-byte tokens')
                        reply['passages'] = [{'span': {'offset': offset, 'length': 256}, 'vector': unit}
                                             for offset in range(0, len(raw), 256)]
                    else:
                        reply['passages'] = [{'span': {'offset': 0, 'length': len(raw)}, 'vector': unit}]
                return reply

            def close(self):
                pass

        qualify._RustLineProcess = Worker
        cases = embedding_cases()
        case0 = {'query': 'database storage', 'notes': [{'body': 'Use the private directory.'}]}
        qualify._qualify_embed(None, ['worker'], cases, [], case0, None)
        timeouts = {case_id: timeout for _op, case_id, timeout in calls}
        documents = [case['id'] for case in cases if case['operation'] == 'document']
        queries = [case['id'] for case in cases if case['operation'] == 'query']
        self.assertIn('document-maximum-latin', documents)
        self.assertEqual(timeouts['document-timing-dense'], qualify.DOCUMENT_EXCHANGE_SECONDS)
        self.assertEqual({timeouts[c] for c in documents}, {qualify.DOCUMENT_EXCHANGE_SECONDS})
        self.assertEqual({timeouts[c] for c in queries}, {qualify.QUERY_EXCHANGE_SECONDS})
        # The release's 255-window document took 98.55 s on an e2-standard-4.
        self.assertGreater(qualify.DOCUMENT_EXCHANGE_SECONDS, 98.55)


class TraceEffectsTests(unittest.TestCase):
    def test_store_names_in_output_are_not_store_writes(self):
        spec = importlib.util.spec_from_file_location('real_package_fixtures', Path(__file__).with_name('test_semantic_package_real.py'))
        fixture = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fixture)
        trace = ('123 write(1<pipe:[12]>, "Microsoft onnxruntime.db connect(", 33) = 33\n'
                 '123 openat(AT_FDCWD, "/home/.cache/Microsoft/onnxruntime.db", O_RDONLY) = 5\n'
                 '123 connect(3<TCP:[42]>, {sa_family=AF_INET}, 16) = -1 ENETUNREACH\n'
                 '123 openat(AT_FDCWD, "/nonexistent/Microsoft/onnxruntime.db", O_CREAT|O_RDWR, 0600) = 4\n'
                 '123 write(4</nonexistent/Microsoft/onnxruntime.db>, "control", 7) = 7\n')
        effects = fixture.trace_effects(trace)
        self.assertEqual(len(effects['connects']), 1)
        self.assertEqual(len(effects['store_mutations']), 2)


if __name__ == '__main__':
    unittest.main()
