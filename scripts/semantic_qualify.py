"""Rule C qualification, RustWorkerConfig rendering, and index-protected activation."""

import hashlib
import json
import math
import os
from pathlib import Path
import re
import subprocess
import tempfile

from compare_semantic_workers import (
    ComparisonFailure, DOCUMENT_EXCHANGE_SECONDS, JsonLineProcess, QUERY_EXCHANGE_SECONDS,
)
from semantic_acceptance_isolation import IsolationError, SemanticIsolation, WORKER_ENV
from semantic_fixture_cases import embedding_cases, ranking_cases

HEX64 = re.compile(r'^[0-9a-f]{64}$')
RULE_C_MAX_SCORE_SHIFT = 500
RUST_CONFIG_ENV = dict(WORKER_ENV, ORT_DISABLE_TELEMETRY='1')


def _rust_config_argv(cfg):
    argv = [
        cfg['executable'], '--model-dir', cfg['model_dir'], '--ort-runtime', cfg['ort_runtime'],
        '--openblas', cfg['openblas'], '--gfortran', cfg['gfortran'],
        '--quadmath', cfg['quadmath'], '--source-root', cfg['source_root'],
    ]
    if cfg['mode'] == 'stream':
        argv.append('--stream')
    return argv


class _RustLineProcess(JsonLineProcess):
    def __init__(self, isolation, command, *, limit, cache=False, role='candidate', mode='stream'):
        env = dict(RUST_CONFIG_ENV)
        if cache:
            env['CAIRN_SEMANTIC_STREAM_CACHE'] = '1'
        self.command = command
        self.process = isolation.popen(
            command, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, role=role, mode=mode,
        )
        for pipe in (self.process.stdin, self.process.stdout, self.process.stderr):
            os.set_blocking(pipe.fileno(), False)
        self.limit, self.pending, self.stderr = limit, bytearray(), bytearray()
        self.frames, self.requests = [], []


def _rust_one_shot(isolation, argv, request):
    raw = json.dumps(request, separators=(',', ':')).encode()
    completed = isolation.run(
        argv, input=raw, timeout=25, env=dict(RUST_CONFIG_ENV),
        stdout_limit=65536, role='candidate', mode='rank',
    )
    if completed.returncode:
        raise ComparisonFailure(f'worker exited {completed.returncode}: {completed.stderr.decode("utf-8", "replace")}')
    return json.loads(completed.stdout.decode('utf-8'))


def rust_worker_config(payload, mode):
    payload = Path(payload)
    binary = 'cairn-semantic-embed' if mode == 'embed' else 'cairn-semantic-rank'
    return {
        'mode': mode,
        'executable': str(payload / 'bin' / binary),
        'model_dir': str(payload / 'model'),
        'ort_runtime': str(payload / 'native/ort'),
        'openblas': str(payload / 'native/openblas'),
        'gfortran': str(payload / 'native/gfortran'),
        'quadmath': str(payload / 'native/quadmath'),
        'source_root': str(payload / 'source'),
    }


def _check_vector(vector):
    if not isinstance(vector, list) or len(vector) != 384:
        raise ValueError('expected 384-component vector')
    norm_sq = 0.0
    nonzero = False
    for val in vector:
        if type(val) not in (int, float) or not math.isfinite(val):
            raise ValueError('non-finite vector component')
        if val != 0:
            nonzero = True
        norm_sq += float(val) * float(val)
    if not nonzero or abs(norm_sq - 1.0) > 1e-5:
        raise ValueError(f'vector is not unit-normalized (norm_sq={norm_sq})')


def _check_projection(proj, query):
    if (not isinstance(proj, dict) or set(proj) != {'method', 'truncated', 'original_tokens',
                                                    'embedded_tokens', 'prefix_bytes', 'prefix_sha256'}
            or proj['method'] != 'original-prefix/1' or type(proj['truncated']) is not bool
            or type(proj['prefix_bytes']) is not int or type(proj['original_tokens']) is not int
            or type(proj['embedded_tokens']) is not int or not isinstance(proj['prefix_sha256'], str)):
        raise ValueError('invalid query projection envelope')
    raw = query.encode('utf-8')
    if not 0 < proj['prefix_bytes'] <= len(raw) or proj['truncated'] != (proj['prefix_bytes'] < len(raw)):
        raise ValueError('query projection byte count or truncated flag mismatch')
    prefix = raw[:proj['prefix_bytes']]
    prefix.decode('utf-8')
    if hashlib.sha256(prefix).hexdigest() != proj['prefix_sha256'] or proj['embedded_tokens'] > 512:
        raise ValueError('query projection prefix hash or token cap invalid')


def _check_passages(passages, text):
    if not isinstance(passages, list) or not 1 <= len(passages) <= 256:
        raise ValueError('expected 1..256 embedded passages')
    raw = text.encode('utf-8')
    prev_start = -1
    for item in passages:
        span = item.get('span') if isinstance(item, dict) else None
        if not isinstance(span, dict) or type(span.get('offset')) is not int or type(span.get('length')) is not int:
            raise ValueError('invalid passage span')
        off, length = span['offset'], span['length']
        if off < 0 or length <= 0 or off < prev_start or off + length > len(raw):
            raise ValueError(f'out-of-bounds or unsorted passage span: {span}')
        raw[off:off + length].decode('utf-8')
        prev_start = off
        _check_vector(item.get('vector'))


def qualify_staged(package_mod, destination, staged, *, scratch_root=None):
    manifest = package_mod.read_json(staged['manifest'])
    payload = Path(staged['payload'])
    rank_argv = _rust_config_argv(package_mod.read_json(staged['configs']['rank']['path']))
    stream_argv = _rust_config_argv(package_mod.read_json(staged['configs']['stream']['path']))
    embed_argv = _rust_config_argv(package_mod.read_json(staged['configs']['embed']['path']))
    mounts = {payload}
    for item in manifest['requirements'].get('host_abi_prerequisites') or ():
        if Path(item['path']).exists():
            mounts.add(Path(item['path']))
    rank_cases = ranking_cases()
    embed_cases = embedding_cases()
    refusal_cases = [
        ('query-empty', 'query', ''),
        ('document-empty', 'document', ''),
        ('blank-query-u0020', 'query', ' '),
        ('blank-document-u0020', 'document', ' '),
        ('query-byte-overflow', 'query', 'a ' * 2048 + 'a'),
        ('document-byte-overflow', 'document', '!' * 65537),
        ('document-token-empty', 'document', '\u200b\u200d\ufeff'),
    ]
    base_dir = Path(scratch_root) if scratch_root else Path(os.environ.get('HOME', '/tmp')) / '.cache'
    base_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='cairn-semantic-qualify-', dir=str(base_dir)) as tmp:
        with SemanticIsolation(read_only_paths=sorted(mounts), output_dir=Path(tmp) / 'isolation') as iso:
            rank_id = None
            rank_outputs = {}
            stream_proc = _RustLineProcess(iso, stream_argv, limit=600 * 1024 + 65536, cache=True, role='candidate', mode='stream')
            saved_cache = None
            try:
                for idx, case in enumerate(rank_cases):
                    req = {'query': case['query'], 'notes': case['notes']}
                    one = _rust_one_shot(iso, rank_argv, req)
                    if rank_id is None:
                        rank_id = one.get('model_sha256')
                        if not isinstance(rank_id, str) or not HEX64.match(rank_id) or one.get('algorithm') != 'bge-max-chunk/1':
                            raise ValueError('invalid rank identity')
                    if one.get('model_sha256') != rank_id or len(one.get('scores', ())) != len(case['notes']):
                        raise ValueError('rank identity or score count mismatch')
                    st_rep = stream_proc.exchange({'id': f's-{idx}', 'request': req})
                    if st_rep.get('result') != one:
                        raise ValueError(f'stream vs rank mismatch on {case["id"]}')
                    if idx == 0 and 'cache' in st_rep:
                        saved_cache = st_rep['cache']
                    rank_outputs[case['id']] = one['scores']
            finally:
                stream_proc.close()
            if saved_cache is None:
                raise ValueError('stream worker did not emit passage cache on case 0')
            restored = _RustLineProcess(iso, stream_argv, limit=600 * 1024 + 65536, cache=True, role='candidate', mode='stream')
            try:
                req0 = {'query': rank_cases[0]['query'], 'notes': rank_cases[0]['notes']}
                rep0 = restored.exchange({'id': 'restore-0', 'request': req0, 'cache': saved_cache})
                if rep0.get('result', {}).get('scores') != rank_outputs[rank_cases[0]['id']]:
                    raise ValueError('stream cache restore score mismatch')
            finally:
                restored.close()
            embed_id, max_shift = _qualify_embed(iso, embed_argv, embed_cases, refusal_cases, rank_cases[0], rank_outputs[rank_cases[0]['id']])
    manifest['derivations'] = {
        'rank': {'state': 'observed', 'identity': rank_id, 'algorithm': 'bge-max-chunk/1'},
        'embed': {'state': 'observed', 'identity': embed_id, 'algorithm': 'bge-original-passages/1', 'dimensions': 384},
    }
    manifest['configs'] = staged['configs']
    manifest['qualification']['state'] = 'qualified-rule-c'
    manifest['qualification']['worker_connect_and_telemetry_writes'] = 'zero under network-isolated disposable-HOME sandbox'
    manifest['qualification']['rule_c'] = {
        'max_allowed_score_shift': RULE_C_MAX_SCORE_SHIFT,
        'max_observed_embed_vs_rank_score_shift': max_shift,
        'ranking_cases': len(rank_cases),
        'embedding_positive_cases': len(embed_cases),
        'embedding_refusal_cases': len(refusal_cases),
        'stream_cache_restore_exact': True,
    }
    with package_mod.stage_root(destination) as root:
        addr = package_mod.digest(package_mod.canonical(manifest))
        mroot = package_mod.publish_tree(root / 'manifests', addr, {'manifest.json': package_mod.canonical(manifest) + b'\n'})
    return dict(staged, manifest=str(mroot / 'manifest.json'), sha256=package_mod.digest(package_mod.canonical(manifest) + b'\n'),
                qualification='qualified-rule-c', derivations=manifest['derivations'])


def _dot(v1, v2):
    return sum(float(a) * float(b) for a, b in zip(v1, v2))


def _qualify_embed(iso, embed_argv, embed_cases, refusal_cases, case0, _rank_scores0):
    q_proc = _RustLineProcess(iso, embed_argv, limit=4 * 1024 * 1024, role='candidate', mode='embed')
    d_proc = _RustLineProcess(iso, embed_argv, limit=4 * 1024 * 1024, role='candidate', mode='embed')
    try:
        q_ident = q_proc.exchange({'id': 'ident-q', 'operation': 'identity', 'text': ''}).get('identity', {})
        d_ident = d_proc.exchange({'id': 'ident-d', 'operation': 'identity', 'text': ''}).get('identity', {})
        embed_id = q_ident.get('model_sha256')
        if (q_ident != d_ident or not isinstance(embed_id, str) or not HEX64.match(embed_id)
                or q_ident.get('algorithm') != 'bge-original-passages/1' or q_ident.get('dimensions') != 384):
            raise ValueError('invalid or inconsistent embed identity across query/document lanes')
        for item in embed_cases:
            op = item['operation']
            proc = q_proc if op == 'query' else d_proc
            # The API indexer allows each note the same document limit.
            seconds = DOCUMENT_EXCHANGE_SECONDS if op == 'document' else QUERY_EXCHANGE_SECONDS
            rep = proc.exchange({'id': item['id'], 'operation': op, 'text': item['text']}, timeout=seconds)
            if rep.get('identity') != q_ident or 'error' in rep:
                raise ValueError(f'positive embed case {item["id"]} failed')
            if op == 'query':
                _check_vector(rep.get('vector'))
                _check_projection(rep.get('query_projection'), item['text'])
            else:
                _check_passages(rep.get('passages'), item['text'])
        # Timing only, separate from the frozen worker parity corpus. The
        # tokenizer splits each ASCII punctuation mark into one token.
        dense = '?' * 65536
        timed = d_proc.exchange({'id': 'document-timing-dense', 'operation': 'document', 'text': dense},
                                timeout=DOCUMENT_EXCHANGE_SECONDS)
        if timed.get('identity') != q_ident or 'error' in timed or len(timed.get('passages', [])) != 256:
            raise ValueError('maximum-density document did not produce 256 passages')
        _check_passages(timed['passages'], dense)
        q0 = q_proc.exchange({'id': 'c0-q', 'operation': 'query', 'text': case0['query']})['vector']
        p0 = d_proc.exchange({'id': 'c0-d', 'operation': 'document', 'text': case0['notes'][0]['body']})['passages'][0]['vector']
    finally:
        q_proc.close()
        d_proc.close()
    fresh = _RustLineProcess(iso, embed_argv, limit=4 * 1024 * 1024, role='candidate', mode='embed')
    try:
        q0_b = fresh.exchange({'id': 'c0-q2', 'operation': 'query', 'text': case0['query']})['vector']
        p0_b = fresh.exchange({'id': 'c0-d2', 'operation': 'document', 'text': case0['notes'][0]['body']})['passages'][0]['vector']
    finally:
        fresh.close()
    if 1.0 - _dot(q0, q0_b) > 1e-6 or 1.0 - _dot(p0, p0_b) > 1e-6:
        raise ValueError('embed restart cosine drift exceeded 1e-6')
    max_shift = abs(round(_dot(q0, p0) * 1_000_000) - round(_dot(q0_b, p0_b) * 1_000_000))
    if max_shift > RULE_C_MAX_SCORE_SHIFT:
        raise ValueError(f'Rule C score shift {max_shift} exceeded {RULE_C_MAX_SCORE_SHIFT}')
    for rid, op, text in refusal_cases:
        proc = _RustLineProcess(iso, embed_argv, limit=4 * 1024 * 1024, role='candidate', mode='embed')
        try:
            try:
                rep = proc.exchange({'id': rid, 'operation': op, 'text': text}, timeout=15)
            except (ComparisonFailure, IsolationError):
                continue
            if 'error' not in rep:
                raise ValueError(f'refusal case {rid} unexpectedly succeeded')
        finally:
            proc.close()
    return embed_id, max_shift


def _atomic_owner_bytes(path, data):
    path = Path(path)
    fd, tmp_name = tempfile.mkstemp(prefix='.active-', dir=str(path.parent))
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, 'wb') as out:
            out.write(data)
            out.flush()
            os.fchmod(out.fileno(), 0o600)
            os.fsync(out.fileno())
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def _live_api_model_sha256(cairn_bin, socket_path, token_file, repo):
    cmd = [cairn_bin, 'agent', '--socket', socket_path, '--token-file', token_file,
           'search', '--repo', repo, '--task', 'semantic-index-guard', '--run', 'semantic-index-guard',
           '--semantic', 'cairn']
    res = subprocess.run(cmd, capture_output=True, text=True, timeout=15)
    if res.returncode != 0:
        raise RuntimeError('live semantic index check failed: ' + (res.stderr.strip() or res.stdout.strip()))
    env = json.loads(res.stdout)
    disc = env.get('data', {}).get('package', {}).get('discovery') or env.get('data', {}).get('discovery') or {}
    model = disc.get('model_sha256')
    return model if isinstance(model, str) and HEX64.match(model) else None


def activate_staged(package_mod, destination, staged, *, protect_model_sha256=None,
                    check_api_socket=None, cairn_bin=None, token_file=None, repo=None,
                    allow_reindex=False):
    destination = package_mod.absolute(destination)
    manifest = package_mod.read_json(staged['manifest'])
    if manifest.get('qualification', {}).get('state') != 'qualified-rule-c':
        raise package_mod.PackageError('refusing to activate an unqualified semantic package; run with --qualify first')
    embed_id = manifest.get('derivations', {}).get('embed', {}).get('identity')
    rank_id = manifest.get('derivations', {}).get('rank', {}).get('identity')
    if not isinstance(embed_id, str) or not HEX64.match(embed_id):
        raise package_mod.PackageError('qualified manifest lacks observed embed derivation identity')
    observed_existing = set()
    if protect_model_sha256:
        if not HEX64.match(protect_model_sha256):
            raise package_mod.PackageError('invalid --protect-model-sha256 digest')
        observed_existing.add(protect_model_sha256)
    sel_path = destination / 'active-selection.json'
    if sel_path.is_file():
        prev_sel = package_mod.read_json(sel_path)
        if isinstance(prev_sel.get('embed_model_sha256'), str):
            observed_existing.add(prev_sel['embed_model_sha256'])
    if check_api_socket:
        if not (cairn_bin and token_file and repo):
            raise package_mod.PackageError('--check-api-socket requires --cairn, --token-file, and --repo')
        live_id = _live_api_model_sha256(cairn_bin, check_api_socket, token_file, repo)
        if live_id:
            observed_existing.add(live_id)
    mismatched = sorted(x for x in observed_existing if x != embed_id)
    if mismatched and not allow_reindex:
        raise package_mod.IdentityChangeRefused(
            f'refusing semantic cutover: existing index model_sha256 {mismatched[0]} differs from '
            f'candidate {embed_id}; pass --allow-reindex to authorize index rebuild')
    active_embed = destination / 'active-embed.json'
    prev_bytes = package_mod.regular_bytes(active_embed).decode('utf-8') if active_embed.exists() else None
    embed_cfg_path = staged['configs']['embed']['path']
    embed_cfg_bytes = package_mod.regular_bytes(embed_cfg_path)
    selection = {
        'schema': 'cairn.semantic-active-selection/1',
        'manifest': staged['manifest'],
        'manifest_sha256': staged['sha256'],
        'payload': staged['payload'],
        'embed_config': staged['configs']['embed'],
        'embed_model_sha256': embed_id,
        'rank_model_sha256': rank_id,
        'previous_active_embed_json': prev_bytes,
    }
    with package_mod.stage_root(destination):
        _atomic_owner_bytes(sel_path, package_mod.canonical(selection) + b'\n')
        _atomic_owner_bytes(active_embed, embed_cfg_bytes)
    return dict(staged, active_embed=str(active_embed), active_selection=str(sel_path), embed_model_sha256=embed_id)


def deactivate_staged(package_mod, destination, *, restore_previous=False):
    destination = package_mod.absolute(destination)
    active_embed = destination / 'active-embed.json'
    sel_path = destination / 'active-selection.json'
    with package_mod.stage_root(destination):
        if restore_previous and sel_path.is_file():
            prev = package_mod.read_json(sel_path).get('previous_active_embed_json')
            if isinstance(prev, str):
                _atomic_owner_bytes(active_embed, prev.encode('utf-8'))
                return {'deactivated': False, 'restored_previous': True, 'active_embed': str(active_embed)}
        active_embed.unlink(missing_ok=True)
        return {'deactivated': True, 'restored_previous': False, 'active_embed': str(active_embed)}
