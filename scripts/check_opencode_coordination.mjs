// Real Go coordinator/API with the installed OpenCode plugin interface.
import assert from "node:assert/strict"
import { mkdir, copyFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { pathToFileURL } from "node:url"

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
// Display-only cue path: a PostToolUse systemMessage renders as a toast (if
// work is waiting) and must never mutate the tool result either way.
const toolOutput = { output: "tool result text", title: "", metadata: {} }
await hooks["tool.execute.after"]({ sessionID: owner.info.sessionID, tool: "read", callID: "call_probe", args: {} }, toolOutput)
assert.equal(toolOutput.output, "tool result text", "Display cue mutated tool output")
for (const toast of toasts) {
  assert.equal(toast.body.title, "Cairn inbox")
  assert(!/[\x00-\x1f\x7f]/.test(toast.body.message), "Toast carried control characters")
}
await hooks.event({ event: { type: "session.idle", properties: { sessionID: owner.info.sessionID } } })
await hooks.dispose()
console.log("OpenCode adapter injects native identity on request copies and leaves on disposal")
