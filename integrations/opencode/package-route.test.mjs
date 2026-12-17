// Focused checks for piece E: the package route (cairn.json) and the
// recent-file hints with per-request-ID stability in plugin.js.
//
// Run with Node 24+ from the repository root:
//
//   node integrations/opencode/package-route.test.mjs
//
// Uses disposable temp directories only; no Cairn store, model, or home.
import assert from "node:assert/strict"
import { existsSync, mkdtempSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { pathToFileURL } from "node:url"
import { randomUUID } from "node:crypto"

const PLUGIN = new URL("./plugin.js", import.meta.url)

function stubHook(dir, name = "hook") {
  // Records each invocation's argv and stdin, then replies with empty JSON.
  const script = join(dir, name + ".mjs")
  const log = join(dir, name + ".jsonl")
  writeFileSync(script, `import { readFileSync, appendFileSync } from "node:fs"
const chunks = []
for await (const chunk of process.stdin) chunks.push(chunk)
appendFileSync(${JSON.stringify(log)}, JSON.stringify({ argv: process.argv.slice(2), input: JSON.parse(Buffer.concat(chunks).toString() || "{}") }) + "\\n")
process.stdout.write("{}")\n`)
  return { script, log }
}

async function loadPlugin(pluginFile, ctx) {
  const warnings = []
  const warn = console.warn
  console.warn = (...args) => warnings.push(args.join(" "))
  try {
    const loaded = await import(pathToFileURL(pluginFile).href + "?" + randomUUID())
    const cleanup = await loaded.default.setup(ctx)
    return { cleanup, warnings }
  } finally {
    console.warn = warn
  }
}

function hostWith({ directory, hooks = {}, toolHooks = {}, mcpServers = {}, asserts = [], deny = new Set() } = {}) {
  return {
    location: { directory, project: { directory } },
    session: {
      hook: async (name, cb) => { hooks[name] = cb },
      get: async ({ sessionID }) => ({ id: sessionID, location: { directory } }),
      context: async () => [],
      synthetic: async () => {},
    },
    tool: { hook: async (name, cb) => { (toolHooks[name] ??= []).push(cb) } },
    mcp: {
      transform: async fn => fn({
        list: async () => Object.entries(mcpServers),
        get: async name => mcpServers[name],
        set: async (name, server) => { mcpServers[name] = server },
        update: async (name, server) => { mcpServers[name] = server },
        remove: async name => { delete mcpServers[name] },
      }),
    },
    permission: {
      assert: async args => {
        asserts.push(args)
        if (deny.has(args.action)) throw new Error("Permission denied: " + args.action)
      },
    },
    event: { subscribe: () => ({ [Symbol.asyncIterator]: () => ({ next: async () => ({ done: true }) }) }) },
  }
}

const readSync = readFileSync

function logged(log) {
  if (!existsSync(log)) return []
  return readSync(log, "utf8").trim().split("\n").filter(Boolean).map(line => JSON.parse(line))
}

// 1. Package route: cairn.json next to plugin.js builds hook commands.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-pkg-"))
  const { script, log } = stubHook(root)
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [process.execPath, script],
  }))
  const hooks = {}
  const toolHooks = {}
  const mcpServers = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile, hostWith({ directory: root, hooks, toolHooks, mcpServers }))
  assert.ok(hooks["prompt"], "prompt hook registered on package route")
  assert.equal(toolHooks["execute.before"]?.length, 2, "permit and hints hooks registered")
  assert.equal(toolHooks["execute.after"]?.length, 1, "after hook registered")
  assert.deepEqual(mcpServers.cairn, { type: "local", command: [process.execPath, "--version"], codemode: false },
    "tool server registered with codemode false")
  await hooks["prompt"]({ sessionID: "ses_pkg", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_pkg", first: true, messages: [] })
  const calls = logged(log)
  assert.ok(calls.length > 0, "stub hook invoked via cairn.json hookCommand")
  for (const call of calls) {
    assert.ok(Array.isArray(call.argv), "argv recorded")
    assert.equal(call.argv[call.argv.length - 2], "--event", "hookCommand gains --event, EVENT")
  }
  const events = calls.map(call => call.argv[call.argv.length - 1])
  assert.ok(events.includes("TurnStart"), "TurnStart sent, got " + JSON.stringify(events))
  assert.ok(!warnings.some(w => w.includes("package configuration invalid")), "no invalid-config warning")
  await cleanup?.()
  console.log("package route uses cairn.json hookCommand with --event: ok")
}

// 2. Staged fallback: no cairn.json, two-file configs still work.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-staged-"))
  const work = join(root, "work")
  mkdirSync(join(work, "plugins"), { recursive: true })
  const { script, log } = stubHook(root)
  const pluginFile = join(work, "plugins", "cairn.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  const memory = { commands: { SessionStart: [process.execPath, script, "memory"] } }
  const coord = { commands: { TurnStart: [process.execPath, script, "coord"] } }
  writeFileSync(join(work, "cairn-lifecycle.json"), JSON.stringify(memory))
  writeFileSync(join(work, "cairn-coordination.json"), JSON.stringify(coord))
  const hooks = {}
  const { cleanup } = await loadPlugin(pluginFile, hostWith({ directory: work, hooks }))
  await hooks["prompt"]({ sessionID: "ses_staged", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_staged", first: true, messages: [] })
  const calls = logged(log)
  assert.ok(calls.some(call => call.argv[0] === "memory"), "memory command from two-file route, got " + JSON.stringify(calls.map(c => c.argv)))
  assert.ok(calls.some(call => call.argv[0] === "coord"), "coordination command from two-file route")
  await cleanup?.()
  console.log("staged two-file route keeps working without cairn.json: ok")
}

// 3. Invalid cairn.json warns and falls back instead of breaking setup.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-invalid-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({ hookCommand: ["relative/path"] }))
  const hooks = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile, hostWith({ directory: root, hooks }))
  assert.equal(Object.keys(hooks).length, 0, "no hooks without a usable configuration")
  assert.ok(warnings.some(w => w.includes("package configuration invalid")), "invalid package config warns")
  await cleanup?.()
  console.log("invalid cairn.json warns and disables hooks: ok")
}

// 4. Missing hook executable skips silently.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-missing-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [join(root, "no-such-program"), "hook"],
  }))
  const hooks = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile, hostWith({ directory: root, hooks }))
  await hooks["prompt"]({ sessionID: "ses_missing", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_missing", first: true, messages: [] })
  assert.ok(!warnings.some(w => w.includes("could not start")), "missing hook program stays silent, got " + JSON.stringify(warnings))
  await cleanup?.()
  console.log("missing hook executable skips silently: ok")
}

// 5. Hints through the plugin hooks: fresh injection, stability, isolation.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-hints-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  // Hint hooks register once the plugin has any configuration; the hook
  // program itself is never reached here because no session turns run.
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [join(root, "no-such-program"), "hook"],
  }))
  const toolHooks = {}
  const asserts = []
  const { cleanup } = await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks, asserts }))
  const befores = toolHooks["execute.before"]
  const afters = toolHooks["execute.after"]
  assert.ok(befores?.length === 2 && afters?.length === 1, "permit, hints and after hooks registered")
  const before = async event => { for (const hook of befores) await hook(event) }
  const after = afters[0]
  const search = async (args = {}, sessionID = "one", tool = "cairn_search") => {
    const event = { tool, sessionID, input: structuredClone(args) }
    await before(event)
    return event.input
  }
  const complete = (tool, input, output, sessionID = "one") =>
    after({ tool, sessionID, status: "completed", input, result: { output } })
  const read = (path, sessionID = "one", type = "text") => complete("read", { path }, { type }, sessionID)

  assert.deepEqual(await search({ query: "guidance" }), { query: "guidance" })
  await read(join(root, "core", "currentness.go"))
  assert.deepEqual(await search(), { entities: [{ kind: "file", name: "core/currentness.go" }] })
  assert.deepEqual(await search({}, "two"), {})
  for (const args of [{ entities: [] }, { browse: true }, { request_id: "retained-request" }, { offset: 1 }]) {
    assert.deepEqual(await search(args), args)
  }
  // Returned request ID keeps its sealed hints across more reads and pages.
  const rid = randomUUID()
  await after({ tool: "cairn_search", sessionID: "one", status: "completed", input: {},
    result: { content: [{ type: "text", text: JSON.stringify({ request_id: rid, query_entities: [{ kind: "file", name: "core/currentness.go" }] }) }] } })
  await read(join(root, "second.go"))
  assert.deepEqual(await search({ request_id: rid, offset: 1 }),
    { request_id: rid, offset: 1, entities: [{ kind: "file", name: "core/currentness.go" }] },
    "retry and later page repeat sealed hints")
  // MCP-namespaced spelling behaves the same (both files read so far).
  assert.deepEqual(await search({ query: "x" }, "one", "cairn_cairn_search"),
    { query: "x", entities: [{ kind: "file", name: "core/currentness.go" }, { kind: "file", name: "second.go" }] })
  await cleanup?.()
  console.log("recent-file hints with per-request-ID stability: ok")
}

// 6. One failing registration leaves the others working.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-guard-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [join(root, "no-such-program"), "hook"],
  }))
  const seen = []
  const ctx = hostWith({ directory: root })
  const hooks = {}
  const toolHooks = {}
  ctx.session.hook = async (name, cb) => { hooks[name] = cb; seen.push(name) }
  ctx.tool.hook = async (name, cb) => {
    if (name === "execute.before") throw new Error("before unavailable")
    ;(toolHooks[name] ??= []).push(cb)
  }
  const { cleanup, warnings } = await loadPlugin(pluginFile, ctx)
  assert.equal(toolHooks["execute.after"]?.length, 1, "after hook still registered when before fails")
  assert.ok(warnings.some(w => w.includes("could not register tool.execute.before.permit")), "permit registration warns")
  assert.ok(warnings.some(w => w.includes("could not register tool.execute.before.hints")), "hints registration warns")
  await cleanup?.()
  console.log("guarded registrations isolate failures: ok")
}

// 7. Permission is asked under today's action names for the package tools.
{
  const root = mkdtempSync(join(tmpdir(), "cairn-permit-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [join(root, "no-such-program"), "hook"],
  }))
  const toolHooks = {}
  const asserts = []
  const deny = new Set(["cairn_agents"])
  await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks, asserts, deny }))
  const [permit] = toolHooks["execute.before"]
  // MCP-namespaced spelling maps to today's adapter action.
  await permit({ tool: "cairn_cairn_search", sessionID: "ses1", agent: "build",
    messageID: "msg1", id: "call1", input: {} })
  assert.equal(asserts.length, 1, "one assert per package tool call")
  assert.equal(asserts[0].action, "cairn_search", "MCP spelling asks under today's action")
  assert.ok(Array.isArray(asserts[0].resources) && asserts[0].resources.length > 0, "non-empty resources enforce rules")
  assert.equal(asserts[0].sessionID, "ses1")
  assert.equal(asserts[0].agent, "build")
  assert.deepEqual(asserts[0].source, { type: "tool", messageID: "msg1", id: "call1" })
  // Native adapter spelling keeps its own permission path: not asked twice.
  await permit({ tool: "cairn_search", sessionID: "ses1", input: {} })
  assert.equal(asserts.length, 1, "native spelling asks nothing here")
  // Unrelated tools are untouched.
  await permit({ tool: "read", sessionID: "ses1", input: { path: "x" } })
  assert.equal(asserts.length, 1, "non-Cairn tools ask nothing")
  // A denial propagates so OpenCode blocks the tool.
  await assert.rejects(
    permit({ tool: "cairn_cairn_agents", sessionID: "ses1", input: {} }),
    /Permission denied: cairn_agents/, "denial reaches OpenCode")
  console.log("permission under today's action names with denial propagation: ok")
}

console.log("package-route checks pass")
