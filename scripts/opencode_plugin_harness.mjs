// Load the Cairn OpenCode 2 plugin with a scripted host context.
//
// The real OpenCode binary covers the hook order (scripts/test_opencode_plugin.py).
// This host drives the same hooks directly, so tests can reach states that a
// scripted model run cannot: failed and interrupted executions, deleted
// sessions, subagents, several directories, and a stop during end-of-turn work.
import { randomUUID } from "node:crypto"
import { existsSync, readFileSync } from "node:fs"
import { pathToFileURL } from "node:url"

// omit names host APIs (keys of the plugin context) that this host does not offer.
export async function start({ plugin, directory, project = directory, sessions = {}, history = {}, omit = [] }) {
  const hooks = {}
  const toolHooks = {}
  const synthetics = []
  const warnings = []
  // deny: actions the permission check refuses; plugins: IDs that plugin.list reports.
  const host = { failSynthetic: false, contextDelay: 0, asserts: [], deny: [], servers: {}, plugins: [] }
  const queued = []
  let wake
  let ended = false
  const iterator = {
    async next() {
      while (!queued.length && !ended) await new Promise(done => { wake = done })
      return queued.length ? { done: false, value: queued.shift() } : { done: true, value: undefined }
    },
    async return() {
      ended = true
      wake?.()
      return { done: true, value: undefined }
    },
  }
  const ctx = {
    location: { directory, project: { directory: project } },
    session: {
      hook: (name, callback) => { hooks[name] = callback },
      get: async ({ sessionID }) => ({ id: sessionID, location: { directory }, ...(sessions[sessionID] ?? {}) }),
      context: async ({ sessionID }) => {
        // The history is read when the delay ends, as a slow read would see it.
        if (host.contextDelay) await new Promise(done => setTimeout(done, host.contextDelay))
        return history[sessionID] ?? []
      },
      synthetic: async input => {
        if (host.failSynthetic) throw new Error("synthetic refused by the host")
        synthetics.push(input)
      },
    },
    tool: { hook: (name, callback) => { (toolHooks[name] ??= []).push(callback) } },
    event: { subscribe: () => ({ [Symbol.asyncIterator]: () => iterator }) },
    permission: {
      assert: async request => {
        host.asserts.push(request)
        if (host.deny.includes(request.action))
          throw Object.assign(new Error("Permission denied: " + request.action), { _tag: "Tool.Error" })
      },
    },
    mcp: { transform: async callback => callback({ set: (name, server) => { host.servers[name] = server } }) },
    plugin: { list: async () => ({ data: host.plugins.map(id => ({ id })) }) },
  }
  for (const key of omit) delete ctx[key]
  const warn = console.warn
  console.warn = (...args) => warnings.push(args.join(" "))
  const loaded = await import(pathToFileURL(plugin).href + "?" + randomUUID())
  const cleanup = await loaded.default.setup(ctx)
  return {
    host, hooks, toolHooks, synthetics, warnings, cleanup, sessions, history,
    restore: () => { console.warn = warn },
    prompt: (sessionID, messageID, text, delivery = "steer") =>
      hooks.prompt({ sessionID, messageID, prompt: { text }, delivery }),
    async step(sessionID, first) {
      const event = { sessionID, first, messages: [] }
      await hooks["experimental.step"](event)
      return event.messages.map(message => message.text)
    },
    idle: sessionID => hooks["experimental.idle"]({ sessionID, background: [] }),
    compaction: sessionID => hooks.compaction({ sessionID }),
    // Each registered tool hook in order; a refusal from execute.before propagates.
    async before(event) {
      for (const callback of toolHooks["execute.before"] ?? []) await callback(event)
    },
    async tool(event) {
      for (const callback of toolHooks["execute.after"] ?? []) await callback(event)
    },
    emit(type, sessionID) {
      queued.push({ type, data: { sessionID } })
      wake?.()
    },
  }
}

// Records written by the stub hook command: {key, event} when it starts, {key, done} when it ends.
export function records(log) {
  return existsSync(log) ? readFileSync(log, "utf8").trim().split("\n").filter(Boolean).map(line => JSON.parse(line)) : []
}

export async function until(predicate, description, timeout = 10000) {
  const deadline = Date.now() + timeout
  while (!(await predicate())) {
    if (Date.now() > deadline) throw new Error("timed out waiting for " + description)
    await new Promise(done => setTimeout(done, 20))
  }
}
