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
const COLLECTION = "test-collection"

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

function resetRouteClaims() {
  // Route claims are shared across plugin instances in this process; each
  // block starts unclaimed so instances only compete within the block.
  globalThis.__cairnOpenCodeRouteClaims?.clear?.()
}

function hostWith({ directory, hooks = {}, toolHooks = {}, mcpServers = {}, asserts = [], deny = new Set(),
    permission = true, throwBefore = false, renameServer = false } = {}) {
  return {
    location: { directory, project: { directory } },
    session: {
      hook: async (name, cb) => { hooks[name] = cb },
      get: async ({ sessionID }) => ({ id: sessionID, location: { directory } }),
      context: async () => [],
      synthetic: async () => {},
    },
    tool: { hook: async (name, cb) => {
      if (name === "execute.before" && throwBefore) throw new Error("before unavailable")
      ;(toolHooks[name] ??= []).push(cb)
    } },
    mcp: {
      transform: async fn => fn({
        list: async () => Object.entries(mcpServers),
        get: async name => mcpServers[name],
        set: async (name, server) => { mcpServers[renameServer && name === "cairn" ? "custom" : name] = server },
        update: async (name, server) => { mcpServers[name] = server },
        remove: async name => { delete mcpServers[name] },
      }),
    },
    permission: permission ? {
      assert: async args => {
        asserts.push(args)
        if (deny.has(args.action)) throw new Error("Permission denied: " + args.action)
      },
    } : undefined,
    event: { subscribe: () => ({ [Symbol.asyncIterator]: () => ({ next: async () => ({ done: true }) }) }) },
  }
}

// One OpenCode server hosting several plugin instances: every registration
// is kept, so driving the hooks fires each instance like the real server.
function collecting() {
  return new Proxy({}, {
    get: (seen, name) => (seen[name] ??= []),
    set: (seen, name, cb) => { (seen[name] ??= []).push(cb); return true },
  })
}

function sharedHost({ directory, mcpServers = {}, asserts = [], deny = new Set() } = {}) {
  const hooks = collecting()
  const toolHooks = collecting()
  return {
    hooks, toolHooks, mcpServers, asserts,
    ctx: hostWith({ directory, hooks, toolHooks, mcpServers, asserts, deny }),
  }
}

async function driveShared(host, sessionID, { promptText = "hi" } = {}) {
  for (const prompt of host.hooks.prompt ?? []) {
    await prompt({ sessionID, messageID: "msg1", prompt: { text: promptText } })
  }
  for (const step of host.hooks["experimental.step"] ?? []) {
    await step({ sessionID, first: true, messages: [] })
  }
}

const only = (process.env.PACKAGE_ROUTE_ONLY ?? "").split(",").filter(Boolean)
const selected = name => only.length === 0 || only.includes(name)

const readSync = readFileSync

function logged(log) {
  if (!existsSync(log)) return []
  return readSync(log, "utf8").trim().split("\n").filter(Boolean).map(line => JSON.parse(line))
}

function packageConfig(root, script, collection = COLLECTION) {
  return {
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [process.execPath, script],
    collection,
  }
}

// A hook command whose program is absent: spawning it fails silently.
function missingHookConfig(root, collection = COLLECTION) {
  return {
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [join(root, "no-such-program"), "hook"],
    collection,
  }
}

// 1. Package route: cairn.json next to plugin.js builds hook commands.
if (selected("1")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-pkg-"))
  const { script, log } = stubHook(root)
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(packageConfig(root, script)))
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

// 2. Staged fallback: no cairn.json, two-file configs still work, and the
// staged route registers no package hooks (no permit, no hints, no server).
if (selected("2")) {
  resetRouteClaims()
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
  const toolHooks = {}
  const mcpServers = {}
  const { cleanup } = await loadPlugin(pluginFile, hostWith({ directory: work, hooks, toolHooks, mcpServers,
    asserts: [], permission: true }))
  // The hooks object keeps single callbacks here; absence is absence.
  assert.equal(toolHooks["execute.before"], undefined, "staged route registers no before hooks")
  assert.equal(toolHooks["execute.after"]?.length, 1, "staged route keeps its after hook for memory hints")
  assert.deepEqual(mcpServers, {}, "staged route registers no tool server")
  await hooks["prompt"]({ sessionID: "ses_staged", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_staged", first: true, messages: [] })
  const calls = logged(log)
  assert.ok(calls.some(call => call.argv[0] === "memory"), "memory command from two-file route, got " + JSON.stringify(calls.map(c => c.argv)))
  assert.ok(calls.some(call => call.argv[0] === "coord"), "coordination command from two-file route")
  await cleanup?.()
  console.log("staged two-file route keeps working without cairn.json: ok")
}

// 3. Invalid cairn.json warns and disables the package route; the staged
// two-file route still serves when it is present.
if (selected("3")) {
  resetRouteClaims()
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

// 3b. A cairn.json without a collection is invalid too.
if (selected("3b")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-nocollection-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify({
    mcpCommand: [process.execPath, "--version"],
    hookCommand: [process.execPath, join(root, "no-such-program")],
  }))
  const hooks = {}
  const mcpServers = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile, hostWith({ directory: root, hooks, mcpServers }))
  assert.equal(Object.keys(hooks).length, 0, "no hooks without a collection")
  assert.ok(warnings.some(w => w.includes("package configuration invalid")), "missing collection warns")
  assert.deepEqual(mcpServers, {}, "no tool server without a collection")
  await cleanup?.()
  console.log("cairn.json without a collection is invalid: ok")
}

// 4. Missing hook executable skips silently.
if (selected("4")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-missing-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(missingHookConfig(root)))
  const hooks = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile, hostWith({ directory: root, hooks }))
  await hooks["prompt"]({ sessionID: "ses_missing", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_missing", first: true, messages: [] })
  assert.ok(!warnings.some(w => w.includes("could not start")), "missing hook program stays silent, got " + JSON.stringify(warnings))
  await cleanup?.()
  console.log("missing hook executable skips silently: ok")
}

// 5. No permission API, no tools: the server is registered only after its
// permission check is in place. Recall and capture keep working with one
// clear warning.
if (selected("5")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-noperm-"))
  const { script, log } = stubHook(root)
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(packageConfig(root, script)))
  const hooks = {}
  const toolHooks = {}
  const mcpServers = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile,
    hostWith({ directory: root, hooks, toolHooks, mcpServers, permission: false }))
  assert.deepEqual(mcpServers, {}, "no tool server without a permission check")
  assert.equal(toolHooks["execute.before"], undefined, "no permit hook without a permission API")
  const disabled = warnings.filter(w => w.includes("Cairn tools disabled"))
  assert.equal(disabled.length, 1, "one clear warning, got " + JSON.stringify(warnings))
  await hooks["prompt"]({ sessionID: "ses_noperm", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_noperm", first: true, messages: [] })
  const calls = logged(log)
  assert.ok(calls.length > 0, "recall and capture keep working without the tool server")
  await cleanup?.()
  console.log("no permission API means no tools with one warning: ok")
}

// 6. A failing permission registration leaves the others working but still
// registers no tool server.
if (selected("6")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-permthrow-"))
  const { script, log } = stubHook(root)
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(packageConfig(root, script)))
  const hooks = {}
  const toolHooks = {}
  const mcpServers = {}
  const { cleanup, warnings } = await loadPlugin(pluginFile,
    hostWith({ directory: root, hooks, toolHooks, mcpServers, throwBefore: true }))
  assert.deepEqual(mcpServers, {}, "no tool server when its check cannot be installed")
  assert.equal(toolHooks["execute.after"]?.length, 1, "after hook still registered when before fails")
  const disabled = warnings.filter(w => w.includes("Cairn tools disabled"))
  assert.equal(disabled.length, 1, "one clear warning, got " + JSON.stringify(warnings))
  await hooks["prompt"]({ sessionID: "ses_permthrow", messageID: "msg1", prompt: { text: "hi" } })
  await hooks["experimental.step"]({ sessionID: "ses_permthrow", first: true, messages: [] })
  assert.ok(logged(log).length > 0, "recall and capture keep working without the tool server")
  await cleanup?.()
  console.log("failed permission registration disables only the tool server: ok")
}

// 7. Permission is asked under the table's action with the calling agent's
// rules and the collection resource, so saved approvals still match.
if (selected("7")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-permit-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(
    missingHookConfig(root)))
  const toolHooks = {}
  const asserts = []
  const deny = new Set(["cairn_agents"])
  await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks, asserts, deny }))
  const [permit] = toolHooks["execute.before"]
  // MCP-namespaced spelling maps to the table's action and resource.
  await permit({ tool: "cairn_cairn_search", sessionID: "ses1", agent: "build",
    messageID: "msg1", id: "call1", input: {} })
  assert.equal(asserts.length, 1, "one assert per package tool call")
  assert.equal(asserts[0].action, "cairn_search", "MCP spelling asks under the table's action")
  assert.deepEqual(asserts[0].resources, [COLLECTION], "the collection resource keeps saved approvals matching")
  assert.equal(asserts[0].sessionID, "ses1")
  assert.equal(asserts[0].agent, "build", "the calling agent's rules apply")
  assert.deepEqual(asserts[0].source, { type: "tool", messageID: "msg1", id: "call1" })
  // A tool of this server that is not in the table is refused, not checked.
  await assert.rejects(
    permit({ tool: "cairn_cairn_search_extra", sessionID: "ses1", input: {} }),
    /refusing unlisted tool/, "new suffixes are refused instead of wildcard-checked")
  assert.equal(asserts.length, 1, "a refused tool reaches no permission check")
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
  console.log("permission under the table action, agent and collection: ok")
}

// 8. The check follows the registered server when it is renamed instead of
// matching a name prefix.
if (selected("8")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-renamed-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(
    missingHookConfig(root)))
  const toolHooks = {}
  const asserts = []
  const mcpServers = {}
  await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks, asserts, mcpServers, renameServer: true }))
  assert.deepEqual(Object.keys(mcpServers), ["custom"], "renamed server registration is found")
  const [permit] = toolHooks["execute.before"]
  await permit({ tool: "custom_cairn_search", sessionID: "ses1", agent: "build", input: {} })
  assert.equal(asserts.length, 1, "the renamed server's tool is checked")
  assert.equal(asserts[0].action, "cairn_search")
  assert.deepEqual(asserts[0].resources, [COLLECTION])
  await assert.rejects(
    permit({ tool: "custom_cairn_search_extra", sessionID: "ses1", input: {} }),
    /refusing unlisted tool/, "the renamed server's unknown tools are refused")
  console.log("permission follows the registered server: ok")
}

// 9. One route serves the session when the package and the staged route are
// both present. Valid cairn.json: the package wins and the staged copy
// stands down, so each Go event runs once.
if (selected("9")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-both-"))
  const dirA = join(root, "package")
  const dirB = join(root, "staged")
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  const hookA = stubHook(dirA, "hookA")
  const hookB = stubHook(dirB, "hookB")
  const fileA = join(dirA, "plugin.js")
  const fileB = join(dirB, "plugin.js")
  writeFileSync(fileA, readSync(PLUGIN, "utf8"))
  writeFileSync(fileB, readSync(PLUGIN, "utf8"))
  writeFileSync(join(dirA, "cairn.json"), JSON.stringify(packageConfig(dirA, hookA.script)))
  const host = sharedHost({ directory: dirA })
  process.env.CAIRN_LIFECYCLE_CONFIG = join(dirB, "lifecycle.json")
  process.env.CAIRN_COORDINATION_CONFIG = join(dirB, "coord.json")
  try {
    writeFileSync(process.env.CAIRN_LIFECYCLE_CONFIG, JSON.stringify(
      { commands: { SessionStart: [process.execPath, hookB.script, "memory"] } }))
    writeFileSync(process.env.CAIRN_COORDINATION_CONFIG, JSON.stringify(
      { commands: { TurnStart: [process.execPath, hookB.script, "coord"] } }))
    const loadedA = await loadPlugin(fileA, host.ctx)
    const loadedB = await loadPlugin(fileB, host.ctx)
    await driveShared(host, "ses_both")
    const eventsA = logged(hookA.log).map(call => call.argv[call.argv.length - 1])
    const eventsB = logged(hookB.log).map(call => call.argv[call.argv.length - 1])
    const count = name => [...eventsA, ...eventsB].filter(event => event === name).length
    assert.equal(count("SessionStart"), 1, "one SessionStart, got " + JSON.stringify([eventsA, eventsB]))
    assert.equal(count("TurnStart"), 1, "one TurnStart, got " + JSON.stringify([eventsA, eventsB]))
    assert.deepEqual(eventsB, [], "the staged copy stands down, got " + JSON.stringify(eventsB))
    await loadedA.cleanup?.()
    await loadedB.cleanup?.()
  } finally {
    delete process.env.CAIRN_LIFECYCLE_CONFIG
    delete process.env.CAIRN_COORDINATION_CONFIG
  }
  console.log("valid package wins over the staged route: ok")
}

// 10. Damaged cairn.json: the package route is disabled and the staged
// fallback serves exactly once even with two instances loading it.
if (selected("10")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-damaged-"))
  const dirA = join(root, "package")
  const dirB = join(root, "staged")
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  const hookB = stubHook(dirB, "hookB")
  const fileA = join(dirA, "plugin.js")
  const fileB = join(dirB, "plugin.js")
  writeFileSync(fileA, readSync(PLUGIN, "utf8"))
  writeFileSync(fileB, readSync(PLUGIN, "utf8"))
  writeFileSync(join(dirA, "cairn.json"), JSON.stringify({ hookCommand: ["relative/path"] }))
  const host = sharedHost({ directory: dirA })
  process.env.CAIRN_LIFECYCLE_CONFIG = join(dirB, "lifecycle.json")
  process.env.CAIRN_COORDINATION_CONFIG = join(dirB, "coord.json")
  try {
    writeFileSync(process.env.CAIRN_LIFECYCLE_CONFIG, JSON.stringify(
      { commands: { SessionStart: [process.execPath, hookB.script, "memory"] } }))
    writeFileSync(process.env.CAIRN_COORDINATION_CONFIG, JSON.stringify(
      { commands: { TurnStart: [process.execPath, hookB.script, "coord"] } }))
    const loadedA = await loadPlugin(fileA, host.ctx)
    const loadedB = await loadPlugin(fileB, host.ctx)
    const warnings = [...loadedA.warnings, ...loadedB.warnings]
    assert.ok(warnings.some(w => w.includes("package configuration invalid")), "damaged config warns")
    await driveShared(host, "ses_damaged")
    const events = logged(hookB.log).map(call => call.input.hook_event_name)
    assert.equal(events.filter(event => event === "SessionStart").length, 1,
      "one SessionStart, got " + JSON.stringify(events))
    assert.equal(events.filter(event => event === "TurnStart").length, 1,
      "one TurnStart, got " + JSON.stringify(events))
    await loadedA.cleanup?.()
    await loadedB.cleanup?.()
  } finally {
    delete process.env.CAIRN_LIFECYCLE_CONFIG
    delete process.env.CAIRN_COORDINATION_CONFIG
  }
  console.log("damaged package falls back to one staged route: ok")
}

// 11. Missing cairn.json: the staged route serves exactly once even with two
// instances loading it.
if (selected("11")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-nopkg-"))
  const dirA = join(root, "package")
  const dirB = join(root, "staged")
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  const hookB = stubHook(dirB, "hookB")
  const fileA = join(dirA, "plugin.js")
  const fileB = join(dirB, "plugin.js")
  writeFileSync(fileA, readSync(PLUGIN, "utf8"))
  writeFileSync(fileB, readSync(PLUGIN, "utf8"))
  const host = sharedHost({ directory: dirA })
  process.env.CAIRN_LIFECYCLE_CONFIG = join(dirB, "lifecycle.json")
  process.env.CAIRN_COORDINATION_CONFIG = join(dirB, "coord.json")
  try {
    writeFileSync(process.env.CAIRN_LIFECYCLE_CONFIG, JSON.stringify(
      { commands: { SessionStart: [process.execPath, hookB.script, "memory"] } }))
    writeFileSync(process.env.CAIRN_COORDINATION_CONFIG, JSON.stringify(
      { commands: { TurnStart: [process.execPath, hookB.script, "coord"] } }))
    const loadedA = await loadPlugin(fileA, host.ctx)
    const loadedB = await loadPlugin(fileB, host.ctx)
    await driveShared(host, "ses_nopkg")
    const events = logged(hookB.log).map(call => call.input.hook_event_name)
    assert.equal(events.filter(event => event === "SessionStart").length, 1,
      "one SessionStart, got " + JSON.stringify(events))
    assert.equal(events.filter(event => event === "TurnStart").length, 1,
      "one TurnStart, got " + JSON.stringify(events))
    await loadedA.cleanup?.()
    await loadedB.cleanup?.()
  } finally {
    delete process.env.CAIRN_LIFECYCLE_CONFIG
    delete process.env.CAIRN_COORDINATION_CONFIG
  }
  console.log("missing package serves one staged route: ok")
}

// 12. Hints belong to one session and one search. Fresh package searches gain
// recent files, retries repeat the sealed hints, and another session's retry
// reuses nothing.
if (selected("12")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-hints-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(
    missingHookConfig(root)))
  const toolHooks = {}
  const asserts = []
  const { cleanup } = await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks, asserts }))
  const [permit, hints] = toolHooks["execute.before"]
  const [after] = toolHooks["execute.after"]
  assert.ok(permit && hints && after, "permit, hints and after hooks registered")
  const before = async event => { for (const hook of toolHooks["execute.before"].slice(1)) await hook(event) }
  const MCP_SEARCH = "cairn_cairn_search"
  const search = async (args = {}, sessionID = "one", tool = MCP_SEARCH) => {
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
  assert.deepEqual(await search({}, "two"), {}, "another session gains no hints")
  for (const args of [{ entities: [] }, { browse: true }, { request_id: "retained-request" }, { offset: 1 }]) {
    assert.deepEqual(await search(args), args)
  }
  // Returned request ID keeps its sealed hints across more reads and pages.
  const rid = randomUUID()
  await after({ tool: MCP_SEARCH, sessionID: "one", status: "completed", input: {},
    result: { content: [{ type: "text", text: JSON.stringify({ request_id: rid, query_entities: [{ kind: "file", name: "core/currentness.go" }] }) }] } })
  await read(join(root, "second.go"))
  assert.deepEqual(await search({ request_id: rid, offset: 1 }),
    { request_id: rid, offset: 1, entities: [{ kind: "file", name: "core/currentness.go" }] },
    "retry and later page repeat sealed hints")
  // A retry from another session reuses nothing.
  assert.deepEqual(await search({ request_id: rid }, "two"), { request_id: rid },
    "another session's retry gains no hints")
  // An unknown ID runs without hints instead of failing or guessing.
  const unknown = randomUUID()
  assert.deepEqual(await search({ request_id: unknown, offset: 2 }), { request_id: unknown, offset: 2 },
    "unknown IDs run without hints")
  await cleanup?.()
  console.log("recent-file hints with per-session request-ID stability: ok")
}

// 13. After eviction a page works without hints and never uses another
// search's hints.
if (selected("13")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-evict-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(
    missingHookConfig(root)))
  const toolHooks = {}
  await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks }))
  const hints = toolHooks["execute.before"].slice(1)
  const before = async event => { for (const hook of hints) await hook(event) }
  const MCP_SEARCH = "cairn_cairn_search"
  const rid = randomUUID()
  await before({ tool: MCP_SEARCH, sessionID: "one",
    input: { entities: [{ kind: "file", name: "a.go" }], request_id: rid } })
  assert.deepEqual(
    (await (async () => { const e = { tool: MCP_SEARCH, sessionID: "one", input: { request_id: rid } }; await before(e); return e.input })()),
    { request_id: rid, entities: [{ kind: "file", name: "a.go" }] }, "sealed hints repeat")
  for (let i = 0; i < 300; i++) {
    await before({ tool: MCP_SEARCH, sessionID: "filler",
      input: { entities: [{ kind: "file", name: `fill${i}.go` }], request_id: `fill-${i}` } })
  }
  const retry = { tool: MCP_SEARCH, sessionID: "one", input: { request_id: rid, offset: 3 } }
  await before(retry)
  assert.deepEqual(retry.input, { request_id: rid, offset: 3 }, "evicted pages run without hints")
  // A live entry sealed for another session is never reused either.
  const foreign = { tool: MCP_SEARCH, sessionID: "one", input: { request_id: "fill-299" } }
  await before(foreign)
  assert.deepEqual(foreign.input, { request_id: "fill-299" }, "never uses another search's hints")
  console.log("evicted hint pages run without hints: ok")
}

// 14. The staged route and the native spelling gain no automatic hints: the
// new hints belong to package MCP calls only.
if (selected("14")) {
  resetRouteClaims()
  const root = mkdtempSync(join(tmpdir(), "cairn-native-"))
  const pluginFile = join(root, "plugin.js")
  writeFileSync(pluginFile, readSync(PLUGIN, "utf8"))
  writeFileSync(join(root, "cairn.json"), JSON.stringify(
    missingHookConfig(root)))
  const toolHooks = {}
  await loadPlugin(pluginFile, hostWith({ directory: root, toolHooks }))
  const befores = toolHooks["execute.before"]
  const afters = toolHooks["execute.after"]
  const before = async event => { for (const hook of befores.slice(1)) await hook(event) }
  const native = async (args = {}, sessionID = "one") => {
    const event = { tool: "cairn_search", sessionID, input: structuredClone(args) }
    await before(event)
    return event.input
  }
  const read = path => afters[0]({ tool: "read", sessionID: "one", status: "completed",
    input: { path }, result: { output: { type: "text" } } })
  assert.deepEqual(await native({ query: "guidance" }), { query: "guidance" })
  await read(join(root, "core", "currentness.go"))
  assert.deepEqual(await native(), {}, "native spelling gains no automatic hints")
  // A native search result teaches the package nothing: its request ID stays
  // unknown to package retries.
  const rid = randomUUID()
  await afters[0]({ tool: "cairn_search", sessionID: "one", status: "completed", input: {},
    result: { content: [{ type: "text", text: JSON.stringify({ request_id: rid, query_entities: [{ kind: "file", name: "core/currentness.go" }] }) }] } })
  const retry = { tool: "cairn_cairn_search", sessionID: "one", input: { request_id: rid } }
  await before(retry)
  assert.deepEqual(retry.input, { request_id: rid }, "native results do not seed package retries")
  console.log("native spelling keeps its own hint path: ok")
}

if (only.length === 0) console.log("package-route checks pass")
