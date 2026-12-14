"""Check V2 tool defaults and Cairn's rejection path with a scripted provider."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess

from opencode_v2_fixture import NativeOpenCode, built_cairn, native_opencode


TOOL = '''import { define } from "@opencode/plugin/promise/plugin"
import { z } from "../node_modules/zod/index.js"

export default define({ id: "cairn.fixture.defaults", async setup(api) {
  await api.tool.transform(registry => {
    for (const declared of [true, false]) {
      registry.add({ name: declared ? "defaults_declared" : "defaults_runtime",
        description: "Return the supplied body with kind defaulting to note.",
        options: { codemode: false },
        input: z.object({ body: z.string(), kind: declared ? z.string().default("note") : z.string().optional() }),
        async execute(args) {
          return { content: [{ type: "text", text: JSON.stringify({ body: args.body, kind: args.kind ?? "note" }) }] }
        },
      })
    }
  })
}})
'''


def check(opencode, output, *, connection=None, extra_cases=(), fixture_root=None, cairn=None):
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    work = output / 'workspace'
    work.mkdir()
    settings = connection or dict(executable=cairn or built_cairn(), socket=work / 'absent.sock',
                                  token_file=work / 'absent.token', repo='fixture:opencode-defaults')
    executable = str(Path(settings['executable']).resolve())
    command = [executable, 'opencode-install', '--project', str(work), '--socket', str(settings['socket']),
               '--token-file', str(settings['token_file']), '--repo', settings['repo']]
    for option, key in [('tokens', 'tokens'), ('max-tokens', 'max_tokens'), ('output-max-bytes', 'output_max_bytes'),
                        ('task', 'task_id'), ('run', 'run_id')]:
        if key in settings:
            command.extend(['--' + option, str(settings[key])])
    for key, value in settings.get('context', {}).items():
        command.extend(['--' + key.replace('_', '-'), value])
    if settings.get('messaging'):
        command.append('--messaging')
    subprocess.run(command, check=True, capture_output=True, text=True, timeout=15, stdin=subprocess.DEVNULL)
    adapter = work / '.opencode/tools/cairn.ts'
    cases = [
        ('declared-omitted', 'defaults_declared', {'body': 'selected lesson'}),
        ('declared-explicit', 'defaults_declared', {'body': 'selected lesson', 'kind': 'lesson'}),
        ('runtime-omitted', 'defaults_runtime', {'body': 'selected lesson'}),
        ('runtime-explicit', 'defaults_runtime', {'body': 'selected lesson', 'kind': 'lesson'}),
        ('declared-invalid', 'defaults_declared', {'body': 'selected lesson', 'kind': 7}),
        ('runtime-invalid', 'defaults_runtime', {'body': 'selected lesson', 'kind': 7}),
        ('adapter-shareable', 'cairn_remember', {'request_id': 'e7cb56d4-3c24-47a9-8705-c694f036130d',
                                               'body': 'selected lesson', 'shareable': 'false'}),
        ('adapter-query', 'cairn_search', {'query': 7}),
        ('adapter-browse', 'cairn_search', {'browse': 'true'}),
        ('adapter-pull', 'cairn_pull', {'request_id': 'invalid'}),
        ('adapter-evidence', 'cairn_pull_evidence', {'expected_sha256': 'invalid'}),
        ('adapter-edit', 'cairn_edit', {'draft': []}),
        ('adapter-history', 'cairn_history', {'record_id': 7}),
        ('adapter-history-repo', 'cairn_history', {'record_id': 'e7cb56d4-3c24-47a9-8705-c694f036130d', 'repo': 'outside'}),
    ]
    cases.extend(extra_cases)
    permissions = {'*': 'deny', **{name: 'allow' for _, name, _ in cases}}
    root = fixture_root or output
    binds = [] if Path(executable).is_relative_to(root) else [(executable, executable, 'ro')]
    fixture = NativeOpenCode(opencode, root, work, permissions, binds=binds)
    (work / '.opencode/plugins/defaults.ts').write_text(TOOL)
    run = fixture.run(cases)
    schema = run['declared']['defaults_declared']['parameters']
    assert schema['properties']['kind']['default'] == 'note', schema
    results = {key: state.get('output', state.get('error')) for key, state in run['results'].items()}
    for name in ('declared-omitted', 'declared-explicit', 'runtime-omitted', 'runtime-explicit'):
        expected = {'body': 'selected lesson', 'kind': 'note' if 'omitted' in name else 'lesson'}
        assert json.loads(results[name]) == expected, (name, results[name])
    for name in ('declared-invalid', 'runtime-invalid'):
        assert 'Invalid arguments' in results[name], (name, results[name])
    for name, _, _ in cases:
        if name == 'adapter-append-ambiguous':
            assert 'INVALID_REQUEST: supply exactly one of body, append, replace, set_sections, draft or evidence_citations' in results[name], (name, results[name])
        elif name.startswith('adapter-'):
            assert 'INVALID_REQUEST: invalid arguments for Cairn tool' in results[name], (name, results[name])
    report = dict(schema='cairn.opencode-defaults-check/1',
                  opencode_sha256=hashlib.sha256(Path(opencode).read_bytes()).hexdigest(),
                  tool_sha256=hashlib.sha256(TOOL.encode()).hexdigest(),
                  adapter_sha256=hashlib.sha256(adapter.read_bytes()).hexdigest(),
                  route='OpenCode V2 standalone with scripted loopback completions',
                  requests=run['requests'], results=results,
                  declared_default_reaches_execute=True, runtime_default_preserves_override=True,
                  invalid_types_reach_execute=False, adapter_invalid_arguments_refused=True,
                  disposable_store_access=connection is not None)
    (output / 'report.json').write_text(json.dumps(report, indent=2) + '\n')
    return report


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--opencode', default='opencode')
    parser.add_argument('--cairn', type=lambda value: Path(value).resolve())
    parser.add_argument('--output', type=lambda value: Path(value).resolve(), required=True)
    args = parser.parse_args()
    print(json.dumps(check(native_opencode(args.opencode), args.output, cairn=args.cairn), indent=2))
