"""Exercise the coordination plugin's real transform and compaction callbacks."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class OpenCodeDocumentarian(unittest.TestCase):
    def test_compaction_keeps_control_and_rechecks_editorial_context(self):
        plugin = Path(__file__).resolve().parents[1] / "integrations/opencode/coordination.ts"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            command = root / "hook.py"
            command.write_text("""
import json, pathlib, sys
root = pathlib.Path(__file__).parent
event = json.load(sys.stdin)
with (root/'events').open('a') as sink:
    print(json.dumps(event), file=sink)
if event.get('documentarian_refresh'):
    context = (root/'current').read_text()
    print(json.dumps({'hookSpecificOutput': {'additionalContext': context}}))
else:
    print(json.dumps({'hookSpecificOutput': {'additionalContext': 'control · 旧'},
                      'cairn': {'documentarian_member': True, 'documentarian_bytes': len('旧'.encode())}}))
""")
            config = root / "config.json"
            config.write_text(json.dumps({"commands": {e: [sys.executable, str(command)] for e in ["TurnStart", "SessionEnd"]}}))
            driver = root / "driver.mjs"
            driver.write_text("""
import assert from 'node:assert/strict'
import { writeFileSync, readFileSync } from 'node:fs'
import plugin from %s
const p = await plugin({ directory: process.cwd(), client: {} })
const output = { messages: [{ info: { id: 'm', role: 'user', sessionID: 's' }, parts: [{ type:'text',text:'work' }]}] }
const parts = () => output.messages[0].parts.map(x => x.text)
const turn = () => p['experimental.chat.messages.transform']({}, output)
const compact = () => p.event({event:{type:'session.compacted',properties:{sessionID:'s'}}})
try {
 await turn()
 assert.deepEqual(parts(),['work','control · 旧'])
 writeFileSync('current','新版')
 await compact(); await turn(); await turn()
 assert.deepEqual(parts(),['work','control · 新版'])
 writeFileSync('current','')
 await compact(); await turn()
 assert.deepEqual(parts(),['work','control · '])
 const calls=readFileSync('events','utf8').trim().split('\\n').map(JSON.parse)
 assert.equal(calls.length,3)
 assert.ok(calls[1].compaction_marker && calls[1].compaction_marker !== calls[2].compaction_marker)
} finally { await p.dispose() }
""" % json.dumps(plugin.as_uri()))
            subprocess.run(["node", str(driver)], cwd=root, check=True, timeout=15,
                           env=dict(os.environ, CAIRN_COORDINATION_CONFIG=str(config)))
