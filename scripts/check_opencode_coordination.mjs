// Real Go coordinator/API with the installed OpenCode plugin interface.
import assert from "node:assert/strict"
import { execFile } from "node:child_process"
import { randomUUID } from "node:crypto"
import { mkdir, copyFile, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { pathToFileURL } from "node:url"
import { promisify } from "node:util"

const runExec = promisify(execFile)

const [root, executable, subcommand, config] = process.argv.slice(2)
await mkdir(join(root, "plugins"), { recursive: true })
await copyFile(new URL("../integrations/opencode/coordination.ts", import.meta.url), join(root, "plugins/coordination.ts"))
const hookArgv = subcommand.endsWith(".py")
  ? [executable, subcommand, "hook", "--config", config]
  : [executable, subcommand, "hook", "--config", config]
const commands = Object.fromEntries(["TurnStart", "TurnEnd", "PostToolUse", "SessionEnd", "Interrupt"].map(event => [event, [...hookArgv]]))
await writeFile(join(root, "cairn-coordination.json"), JSON.stringify({ commands, config }))
const plugin = (await import(pathToFileURL(join(root, "plugins/coordination.ts")))).default
const toasts = []
const client = { tui: { showToast: async (arg) => { toasts.push(arg) } } }
const hooks = await plugin({ directory: root, client })
const owner = { info: { role: "user", id: "msg_probe", sessionID: "ses_coordination", model: { providerID: "fixture", modelID: "probe" } },
  parts: [{ type: "text", text: "PRIVATE PROMPT NOT FOR DIRECTORY" }] }
for (let i = 0; i < 2; i++) {
  const request = { messages: structuredClone([owner]) }
  await hooks["experimental.chat.messages.transform"]({}, request)
  assert(request.messages[0].parts.some(p => p.synthetic && p.text.includes("Cairn session agent-")))
  assert.equal(owner.parts.length, 1, "Plugin mutated retained history")
}
// Queue a pending notice to this session so PostToolUse emits a real
// display-only systemMessage and renders it through client.tui.showToast
// without mutating the tool output.
const cfg = JSON.parse(await readFile(config, "utf8"))
const { stdout: agentsRaw } = await runExec(cfg.cairn, [
  "agents", "list", "--socket", cfg.socket, "--token-file", cfg.token_file,
  "--repo", cfg.repo, "--harness", "opencode",
])
const agentsList = JSON.parse(agentsRaw).data.agents
const selfAgent = agentsList.find(a => a.native_session_id === owner.info.sessionID)
assert(selfAgent, "OpenCode session not registered before PostToolUse")
const { stdout: noteRaw } = await runExec(cfg.cairn, [
  "agent", "--socket", cfg.socket, "--token-file", cfg.token_file,
  "remember", "--repo", cfg.repo, "--shareable", "--request-id", randomUUID(),
  "pending cue probe",
])
const note = JSON.parse(noteRaw).data
await runExec(cfg.cairn, [
  "publish", "--socket", cfg.socket, "--token-file", cfg.token_file,
  "--repo", cfg.repo, "--request-id", randomUUID(), "--to", selfAgent.inbox,
  "--kind", "notice", "--action", "none", "--version", String(note.version),
  note.record_id,
])
const toolOutput = { output: "tool result text", title: "", metadata: {} }
await hooks["tool.execute.after"]({ sessionID: owner.info.sessionID, tool: "read", callID: "call_probe", args: {} }, toolOutput)
assert.equal(toolOutput.output, "tool result text", "Display cue mutated tool output")
assert.equal(toasts.length, 1, "Expected PostToolUse display-only toast when work is waiting")
assert.equal(toasts[0].body.title, "Cairn inbox")
assert(toasts[0].body.message.includes("1 notice waiting"), `Unexpected toast message: ${toasts[0].body.message}`)
assert(!/[\x00-\x1f\x7f]/.test(toasts[0].body.message), "Toast carried control characters")
await hooks.event({ event: { type: "session.idle", properties: { sessionID: owner.info.sessionID } } })
await hooks.dispose()
console.log("OpenCode adapter injects native identity on request copies and leaves on disposal")
