// Cairn for OpenCode 2: automatic recall, selected capture and inbox delivery.
//
// Plain JavaScript with no dependencies. The shared Go lifecycle program does
// the work; this file maps OpenCode 2 plugin hooks onto the Go hook events.
// Every Go call goes through cairn() below. A Cairn failure is logged and never
// blocks or fails the OpenCode session.
import { spawn } from "node:child_process"
import { randomUUID } from "node:crypto"
import { access, readFile } from "node:fs/promises"
import { basename, isAbsolute, join, parse, relative, resolve, sep } from "node:path"
import { fileURLToPath } from "node:url"

// Go hook events per role and their time limits in seconds.
const EVENTS = {
  memory: { SessionStart: 13, UserPromptSubmit: 13, PostToolUse: 13, PostToolUseFailure: 13, PreCompact: 150, SessionEnd: 150 },
  coordination: { TurnStart: 15, TurnEnd: 15, PostToolUse: 1, SessionEnd: 2 },
}
const CONFIG = { memory: "cairn-lifecycle.json", coordination: "cairn-coordination.json" }
const ENV = { memory: "CAIRN_LIFECYCLE_CONFIG", coordination: "CAIRN_COORDINATION_CONFIG" }
// The rendered package keeps this file and its one configuration side by side.
const PACKAGE_CONFIG = "cairn.json"
// OpenCode stops its server's process group when a one-shot run ends. Saving notes and
// leaving run in their own process group so that this stop does not cut them off.
const DETACHED = new Set(["PreCompact", "SessionEnd"])
const MAX_REPLY = 1024 * 1024
const DIALOGUE_WAIT_MS = 5000 // compaction waits this long for the dialogue to be read
const RECALL_WAIT_MS = 20000 // a model step waits this long for earlier recall and file hints, then skips recall
const MAX_SESSIONS = 128 // idle owner sessions, least recently used first out
const MAX_CHILDREN = 1024 // subagent sessions remembered so they are not looked up again
const MAX_CONTINUATIONS = 3 // inbox continuations admitted at one turn's end
const DIALOGUE_MESSAGES = 64
const DIALOGUE_BYTES = 24000
const FILE_TOOLS = { read: "Read", edit: "Edit", write: "Write" }
// The MCP server name this plugin registers. The server names its tools
// `<server>_<tool>`, as OpenCode namespaced the probe server's `echo` tool
// `probe_echo`.
const CAIRN_SERVER = "cairn"
// Every tool the package server can offer, with the adapter action its
// permission check asks under (the same name, so existing allow/ask/deny
// rules keep working). A tool that is not in this table is refused instead
// of checked. Native adapter tools assert in their own execute and are left
// alone here, keeping each Cairn call checked exactly once.
const CAIRN_MCP_TOOLS = new Set([
  "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember",
  "cairn_prepare_note", "cairn_edit", "cairn_history", "cairn_assessments",
  "cairn_assess", "cairn_client_info",
  "cairn_agents", "cairn_send", "cairn_inbox", "cairn_ack", "cairn_complete",
  "cairn_renew", "cairn_event_status", "cairn_campaign",
  "cairn_dispatch_status", "cairn_documentarian_status", "cairn_documentarian_propose",
  "cairn_documentarian_claim", "cairn_documentarian_apply",
])
// Exactly one route serves a session when the package and the staged route
// are both installed. Claims are shared across plugin instances in this
// server process; the check runs inside cairn() so queued work keeps the
// reviewed order and only the duplicate Go call is skipped. A valid package
// always wins both roles; staged routes keep the role no package claimed.
const routeClaims = (globalThis.__cairnOpenCodeRouteClaims ??= new Map())
const MAX_RECENT_FILES = 16 // distinct file names per session
const MAX_RECENT_SESSIONS = 128
const MAX_REMEMBERED_SEARCHES = 256 // request IDs with their effective hints
const HINT_LIFETIME = 15 * 60 * 1000 // file hints and remembered searches expire together

function warn(message, error) {
  console.warn("Cairn: " + message + (error ? ": " + (error?.message ?? String(error)) : ""))
}

// The staged route publishes this file as plugins/cairn-lifecycle.ts and
// plugins/cairn-coordination.ts; each copy serves only its own role.
function selectedRoles() {
  let name = ""
  try { name = basename(fileURLToPath(import.meta.url)) } catch {}
  if (name.startsWith("cairn-lifecycle")) return ["memory"]
  if (name.startsWith("cairn-coordination")) return ["coordination"]
  return ["memory", "coordination"]
}

async function loadCommands(role) {
  const path = process.env[ENV[role]] || fileURLToPath(new URL("../" + CONFIG[role], import.meta.url))
  let config
  try {
    config = JSON.parse(await readFile(path, "utf8"))
  } catch (error) {
    if (error?.code !== "ENOENT") warn(role + " configuration unreadable", error)
    return undefined
  }
  const commands = {}
  for (const event of Object.keys(EVENTS[role])) {
    const argv = config?.commands?.[event]
    if (Array.isArray(argv) && argv.length && argv.every(word => typeof word === "string" && word && !word.includes("\0")))
      commands[event] = argv
  }
  return Object.keys(commands).length ? commands : undefined
}

// The package route reads the single cairn.json file next to this file. Each
// array holds an argument vector whose first element is an absolute executable
// path. hookCommand gains "--event", EVENT per hook invocation; mcpCommand is
// the tool server command and runs as given. collection names the Cairn
// collection the permission check asks under, the same resource the native
// adapter asserts, so saved approvals still match. Returns undefined when the
// file is absent or invalid, so the staged two-file route keeps working.
function validPackageArgv(argv) {
  return Array.isArray(argv) && argv.length > 0
    && argv.every(word => typeof word === "string" && word && !word.includes("\0"))
    && isAbsolute(argv[0])
}

function validCollection(value) {
  return typeof value === "string" && value.trim() !== "" && value !== "*" &&
    Buffer.byteLength(value, "utf8") <= 256 && !/[\0\uD800-\uDFFF]/u.test(value)
}

async function loadPackageCommands() {
  let path = ""
  try {
    path = fileURLToPath(new URL("./" + PACKAGE_CONFIG, import.meta.url))
  } catch (error) {
    warn("package configuration location unreadable", error)
    return undefined
  }
  let config
  try {
    config = JSON.parse(await readFile(path, "utf8"))
  } catch (error) {
    if (error?.code !== "ENOENT") warn("package configuration unreadable", error)
    return undefined
  }
  if (!validPackageArgv(config?.mcpCommand) || !validPackageArgv(config?.hookCommand) ||
      !validCollection(config?.collection)) {
    warn("package configuration invalid: mcpCommand and hookCommand must each be a vector starting with an absolute path, and collection must name the collection")
    return undefined
  }
  return { mcpCommand: config.mcpCommand, hookCommand: config.hookCommand, collection: config.collection }
}

// The name this plugin registered its tool server under, found by its
// command rather than by name so a renamed server stays checked.
async function boundServerName(servers, command) {
  try {
    const listed = await servers.list()
    const entries = Array.isArray(listed) ? listed : Object.entries(listed ?? {})
    const byName = new Map(entries)
    const same = name => {
      const def = byName.get(name)
      return Array.isArray(def?.command) &&
        def.command.length === command.length &&
        def.command.every((word, index) => word === command[index])
    }
    if (same(CAIRN_SERVER)) return CAIRN_SERVER
    for (const [name] of entries) {
      if (name !== CAIRN_SERVER && same(name)) return name
    }
  } catch {}
  return CAIRN_SERVER
}

function delay(ms, value) {
  return new Promise(done => setTimeout(done, ms, value).unref?.())
}

function contextOf(reply) {
  const text = reply?.hookSpecificOutput?.additionalContext
  return typeof text === "string" ? text : ""
}

// Successful file-tool results contribute these paths as recent-file hints.
function observedHintPaths(event) {
  const input = event.input
  const output = event.result?.output
  switch (event.tool) {
    case "read": {
      const type = output?.type
      return type === "text" || type === "media" ? [input?.path] : []
    }
    case "edit":
    case "write":
      return [input?.path ?? input?.filePath]
    case "grep":
    case "glob":
      if (!Array.isArray(output)) return []
      return output.flatMap(match => {
        const entry = event.tool === "grep" ? match?.entry : match
        return entry?.type === "file" ? [entry.path] : []
      })
    default:
      return []
  }
}

function containedHintFile(workspace, path) {
  if (typeof path !== "string" || !path || /[\p{Cc}\uD800-\uDFFF]/u.test(path)) return undefined
  const name = relative(workspace, resolve(workspace, path)).split(sep).join("/")
  if (!name || name === ".." || name.startsWith("../") || isAbsolute(name) ||
      name.trim() !== name || Buffer.byteLength(name, "utf8") > 512 || /[\\:\p{Cc}\uD800-\uDFFF]/u.test(name)) return undefined
  return name
}

function isHintEntry(entry) {
  return entry && typeof entry === "object" && (entry.kind === "file" || entry.kind === "symbol") &&
    typeof entry.name === "string" && entry.name && Buffer.byteLength(entry.name, "utf8") <= 512
}

function validHintEntities(value) {
  return Array.isArray(value) && value.length > 0 && value.length <= 64 && value.every(isHintEntry)
}

// Find a search receipt's request ID and effective hints inside a tool result
// without assuming where OpenCode nests the tool output. Strings that look
// like JSON are parsed once, so a text envelope around the result still works.
function findSearchHints(value, depth) {
  if (value === null || value === undefined || depth < 0) return undefined
  if (typeof value === "string") {
    const text = value.trim()
    if (text.length < 2 || text.length > 200000 || !text.startsWith("{")) return undefined
    try {
      return findSearchHints(JSON.parse(text), depth - 1)
    } catch {
      return undefined
    }
  }
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = findSearchHints(item, depth - 1)
      if (found) return found
    }
    return undefined
  }
  if (typeof value === "object") {
    if (typeof value.request_id === "string" && value.request_id && value.request_id.length <= 240 &&
        validHintEntities(value.query_entities))
      return { request_id: value.request_id,
        query_entities: value.query_entities.map(entry => ({ kind: entry.kind, name: entry.name })) }
    for (const key of Object.keys(value)) {
      const found = findSearchHints(value[key], depth - 1)
      if (found) return found
    }
  }
  return undefined
}

const ROLES = selectedRoles()

export default {
  // OpenCode keeps one plugin per id, so each staged copy needs its own.
  id: ROLES.length === 1 ? "cairn.opencode." + ROLES[0] : "cairn.opencode",
  async setup(ctx) {
    const commands = {}
    // The installed package names one configuration; the staged route keeps
    // its two files until every installation has switched.
    const packaged = await loadPackageCommands()
    if (packaged) {
      for (const role of ROLES) {
        commands[role] = {}
        for (const event of Object.keys(EVENTS[role]))
          commands[role][event] = [...packaged.hookCommand, "--event", event]
      }
    } else {
      for (const role of ROLES) {
        const loaded = await loadCommands(role)
        if (loaded) commands[role] = loaded
      }
    }
    if (!commands.memory && !commands.coordination) return
    // This instance's route claim. A valid package claims both roles even
    // when staged copies are installed; otherwise the first staged route to
    // set up keeps each role. The check inside cairn() stands the loser down.
    const claim = randomUUID()
    for (const role of ROLES) {
      if (!commands[role]) continue
      if (packaged) routeClaims.set(role, claim)
      else if (!routeClaims.has(role)) routeClaims.set(role, claim)
    }
    const collection = packaged?.collection
    // The effective tool server name, found at registration; empty until the
    // server is registered. Hints name only the bound search tool.
    let mcpServerName = ""
    let searchToolName = ""
    let permitInstalled = false
    const directory = ctx.location?.directory
    const project = ctx.location?.project?.directory
    const sessions = new Map() // owner session ID -> session, least recently used first
    const lookups = new Map() // session ID -> lookup in progress
    const children = new Set() // subagent session IDs
    const starting = new Set() // captures not yet handed to their own process
    const recentFiles = new Map() // session ID -> Map(file name -> read time), least recently used first
    const rememberedSearches = new Map() // search request ID -> {session, entities, at}, oldest first
    let closing = false
    let listening = true
    let pruning
    let stop
    const stopping = new Promise(done => { stop = done })

    // The one place that runs the Go lifecycle program. It resolves to the
    // parsed reply, or undefined when the event is not selected or fails.
    // `handed` runs once the command has its whole input, or has failed.
    function cairn(role, event, sessionID, fields = {}, handed = () => {}) {
      const argv = commands[role]?.[event]
      if (!argv) { handed(); return Promise.resolve(undefined) }
      // Another route serves this role; keep the queued order and skip only
      // the duplicate Go call.
      if (routeClaims.get(role) !== claim) { handed(); return Promise.resolve(undefined) }
      const input = JSON.stringify({ session_id: sessionID, cwd: fields.cwd ?? directory, hook_event_name: event,
        ...(role === "coordination" ? { host_pid: process.pid } : {}), ...fields })
      return new Promise(done => {
        let stdout = ""
        let stderr = ""
        let timer
        let settled = false
        const finish = (reply, problem) => {
          if (settled) return
          settled = true
          clearTimeout(timer)
          handed()
          if (problem) warn(`${role} ${event} ${problem}`, stderr.trim() || undefined)
          done(reply)
        }
        let child
        try {
          // Bun honors `detached` for spawn but not for execFile.
          child = spawn(argv[0], argv.slice(1), { stdio: ["pipe", "pipe", "pipe"], detached: DETACHED.has(event) })
        } catch (error) {
          return finish(undefined, error?.code === "ENOENT" ? undefined : "could not start: " + (error?.message ?? error))
        }
        // A detached command leads its own process group; stop the whole group. Other
        // commands share OpenCode's group, so only the command itself is stopped.
        const kill = () => {
          try { DETACHED.has(event) ? process.kill(-child.pid, "SIGTERM") : child.kill("SIGTERM") } catch {}
        }
        timer = setTimeout(() => { kill(); finish(undefined, "timed out") }, EVENTS[role][event] * 1000)
        child.stdout.setEncoding("utf8")
        child.stderr.setEncoding("utf8")
        child.stdout.on("data", chunk => {
          stdout += chunk
          if (stdout.length > MAX_REPLY) { kill(); finish(undefined, "reply too large") }
        })
        child.stderr.on("data", chunk => { if (stderr.length < 4096) stderr += chunk })
        // A missing hook program means Cairn is not installed at the packaged
        // path; skip the event silently instead of warning on every hook.
        child.on("error", error => finish(undefined,
          error?.code === "ENOENT" ? undefined : "could not start: " + error.message))
        child.on("close", (code, signal) => {
          if (code !== 0) return finish(undefined, signal ? "stopped by " + signal : "exited with status " + code)
          try { finish(JSON.parse(stdout || "{}")) } catch { finish(undefined, "returned invalid JSON") }
        })
        child.stdin.on("error", () => {})
        child.stdin.end(input, handed)
      })
    }

    // Each session has two queues. "turns": turn starts, turn ends and leaving, in arrival
    // order. "memory": recall and file hints; the Go engine refuses a memory call for a
    // session while another holds its state. Captures have their own queue (capture()).
    function enqueue(state, queue, job) {
      return state[queue] = state[queue].then(job).catch(error => warn("Cairn work failed", error))
    }

    async function memoryDisabled(cwd) {
      if (!commands.memory || process.env.CAIRN_LIFECYCLE_DISABLED === "1" || process.env.CAIRN_LIFECYCLE_CHILD === "1") return true
      for (const root of new Set([cwd, project].filter(Boolean))) {
        try { await access(join(root, ".cairn-no-memory")); return true } catch {}
      }
      return false
    }

    // A session is classified before it is kept: subagents get no Cairn context. Idle owner
    // sessions are forgotten least recently used first; one with an open turn or a prompt
    // waiting for its step is kept. Pruning waits for the current hooks, so that a session
    // just looked up gets its prompt first.
    function prune() {
      pruning ??= setTimeout(() => {
        pruning = undefined
        for (const [id, entry] of sessions) {
          if (sessions.size <= MAX_SESSIONS) break
          if (!entry.prompts.length && !entry.turn) sessions.delete(id)
        }
      }, 0)
      pruning.unref?.()
    }

    function session(id) {
      const known = sessions.get(id)
      if (known) {
        sessions.delete(id)
        sessions.set(id, known)
        return Promise.resolve(known)
      }
      if (children.has(id)) return Promise.resolve(undefined)
      if (!lookups.has(id)) lookups.set(id, ctx.session.get({ sessionID: id }).then(info => {
        if (info?.parentID) {
          children.add(id)
          if (children.size > MAX_CHILDREN) children.delete(children.values().next().value)
          return undefined
        }
        const state = {
          id, cwd: info?.location?.directory ?? directory, model: "", started: false, compacted: false, lastPrompt: "",
          marker: undefined, editorial: false, cue: false, registered: false, prompts: [], turn: undefined,
          turns: Promise.resolve(), memory: Promise.resolve(), captures: Promise.resolve(),
        }
        sessions.set(id, state)
        prune()
        return state
      }).finally(() => lookups.delete(id)))
      return lookups.get(id)
    }

    // A session without its own model runs on a default that is resolved after this step,
    // so a new session reports its model from its second turn.
    async function model(state) {
      try {
        const info = await ctx.session.get({ sessionID: state.id })
        if (info?.location?.directory) state.cwd = info.location.directory
        if (info?.model) return `${info.model.providerID}/${info.model.id}`
      } catch {}
      return state.model
    }

    async function dialogue(id) {
      const history = await ctx.session.context({ sessionID: id })
      const messages = []
      for (const message of history ?? []) {
        const text = message?.type === "user" ? message.text
          : message?.type === "assistant" ? (message.content ?? []).filter(part => part?.type === "text").map(part => part.text).join("\n")
          : ""
        if (typeof text === "string" && text.trim()) messages.push({ role: message.type, text })
      }
      // Newest first within the byte budget; the Go engine applies its own bounds too.
      const bounded = []
      let room = DIALOGUE_BYTES
      for (const message of messages.slice(-DIALOGUE_MESSAGES).reverse()) {
        if (!room) break
        const bytes = Buffer.from(message.text)
        bounded.unshift({ role: message.role, text: bytes.length <= room ? message.text
          : "[excerpt truncated]\n" + bytes.subarray(0, room).toString("utf8") })
        room -= Math.min(bytes.length, room)
      }
      return bounded
    }

    // Read the dialogue now and save notes after the session's earlier captures, which hold
    // its capture lock; recall does not wait for them. At a stop, waiting captures start at
    // once (Go refuses one while its session is still capturing) and the stop waits until
    // each has its input, since a capture runs in its own process group and outlives the
    // server. Resolves once the dialogue has been read.
    function capture(state, event) {
      if (!commands.memory || (event === "SessionEnd" && !state.started)) return undefined
      const snapshot = dialogue(state.id)
      let handed
      const ready = new Promise(done => { handed = done })
      starting.add(ready)
      void ready.then(() => starting.delete(ready))
      const earlier = state.captures
      state.captures = (async () => {
        await Promise.race([earlier, stopping])
        if (await memoryDisabled(state.cwd)) return
        const reply = await cairn("memory", event, state.id, { cwd: state.cwd, messages: await snapshot }, handed)
        if (typeof reply?.systemMessage === "string" && reply.systemMessage) console.info("Cairn: " + reply.systemMessage)
      })().catch(error => warn("capture failed", error)).finally(handed)
      return snapshot.catch(() => {})
    }

    async function recall(state, event, fields) {
      let started = false
      let skipped = false
      const work = enqueue(state, "memory", () => {
        if (skipped) return undefined
        started = true
        return cairn("memory", event, state.id, { cwd: state.cwd, ...fields })
      })
      const first = await Promise.race([work, delay(RECALL_WAIT_MS, delay)])
      if (first !== delay) return first
      if (started) return work
      skipped = true
      warn("recall skipped because earlier memory work for this session is still running")
      return undefined
    }

    // A file hint or tool failure, after earlier memory work of the session.
    function observe(state, event, fields) {
      void enqueue(state, "memory", async () => {
        if (!await memoryDisabled(state.cwd)) await cairn("memory", event, state.id, { cwd: state.cwd, ...fields })
      })
    }

    function pruneHints(now) {
      for (const [id, files] of recentFiles) {
        for (const [name, readAt] of files) if (now - readAt >= HINT_LIFETIME) files.delete(name)
        if (files.size === 0) recentFiles.delete(id)
      }
      for (const [id, entry] of rememberedSearches)
        if (now - entry.at >= HINT_LIFETIME) rememberedSearches.delete(id)
    }

    // The exact entities sent for one session's search, kept under the request
    // the server returned so a retry or later page repeats them. An empty
    // list is kept too: it disables hints for that search. Lookups require
    // the same session, so after eviction a page runs without hints instead
    // of reusing another search's.
    function rememberSearchHints(requestID, sessionID, entities) {
      if (typeof requestID !== "string" || !requestID || requestID.length > 240) return
      if (typeof sessionID !== "string" || !sessionID || Buffer.byteLength(sessionID) > 240) return
      if (!Array.isArray(entities) || entities.length > 64 || !entities.every(isHintEntry)) return
      rememberedSearches.delete(requestID)
      rememberedSearches.set(requestID,
        { session: sessionID, entities: entities.map(entry => ({ kind: entry.kind, name: entry.name })), at: Date.now() })
      while (rememberedSearches.size > MAX_REMEMBERED_SEARCHES)
        rememberedSearches.delete(rememberedSearches.keys().next().value)
    }

    // Session-local file observations for search hints. Instance-local, never
    // persisted, and independent of memory recall: hints only change what a
    // later fresh search submits.
    function noteFileReads(event) {
      const workspace = isAbsolute(directory ?? "") ? resolve(directory) : undefined
      // OpenCode may supply the filesystem root outside a workspace.
      if (event.status !== "completed" || !workspace || workspace === parse(workspace).root) return
      const id = event.sessionID
      if (!id || Buffer.byteLength(id) > 240) return
      const now = Date.now()
      pruneHints(now)
      const names = new Set(observedHintPaths(event)
        .map(path => containedHintFile(workspace, path)).filter(name => name !== undefined))
      if (!names.size) return
      const files = recentFiles.get(id) ?? new Map()
      for (const name of names) {
        files.delete(name)
        files.set(name, now)
      }
      while (files.size > MAX_RECENT_FILES) files.delete(files.keys().next().value)
      recentFiles.delete(id)
      recentFiles.set(id, files)
      while (recentFiles.size > MAX_RECENT_SESSIONS) recentFiles.delete(recentFiles.keys().next().value)
    }

    async function hasHistory(id) {
      try {
        return (await ctx.session.context({ sessionID: id })).some(m => m?.type === "user" || m?.type === "assistant")
      } catch { return false }
    }

    // In the session's turn queue: starts a turn that its first step created.
    async function admit(state, turn, previous) {
      // An earlier turn that never ended is not ended later by a late event.
      if (previous) previous.ended = true
      // Interrupted while it waited: nothing to start or settle.
      if (turn.ended) return ""
      turn.admitted = true
      const marker = state.marker
      state.marker = undefined
      state.cue = false
      if (!commands.coordination) return ""
      const reply = await cairn("coordination", "TurnStart", state.id, { cwd: state.cwd, model: await model(state),
        turn_id: turn.id, ...(marker ? { source: "compact", compaction_marker: marker } : {}) })
      state.registered = true
      state.editorial = reply?.cairn?.documentarian_member === true
      return contextOf(reply)
    }

    // In the session's turn queue: context for a later step of the turn.
    async function refresh(state, turn) {
      if (turn.ended || !commands.coordination) return ""
      if (state.marker) {
        // After compaction inside a turn, refresh only a documentarian's editorial context.
        const marker = state.marker
        state.marker = undefined
        if (!state.editorial) return ""
        return contextOf(await cairn("coordination", "TurnStart", state.id, { cwd: state.cwd, turn_id: turn.id,
          source: "compact", compaction_marker: marker, documentarian_refresh: "1" }))
      }
      if (!state.cue) return ""
      state.cue = false
      return contextOf(await cairn("coordination", "PostToolUse", state.id, { cwd: state.cwd, turn_id: turn.id }))
    }

    // In the session's turn queue. Resolves to true when an inbox item continues the execution.
    async function end(state, turn, continuing) {
      if (turn.ended) return false
      if (commands.coordination) {
        const fields = { cwd: state.cwd, turn_id: turn.id }
        const reply = await cairn("coordination", "TurnEnd", state.id, fields)
        const reason = reply?.decision === "block" && typeof reply.reason === "string" ? reply.reason.trim() : ""
        if (reason && continuing && turn.continuations < MAX_CONTINUATIONS && !closing) {
          try {
            // Like a Claude Stop hook that blocks: the item arrives in this execution.
            await ctx.session.synthetic({ sessionID: state.id, text: reason, description: "Cairn inbox" })
            turn.continuations++
            return true
          } catch (error) {
            warn("could not deliver the inbox reminder", error)
          }
        }
        // The reminder cannot reach the model: the execution failed or stopped, or the
        // continuations are used up. Ending the turn again settles the delivery (Cairn
        // records processing_failed) instead of holding it against the next turn.
        if (reason) await cairn("coordination", "TurnEnd", state.id, fields)
      }
      turn.ended = true
      if (state.turn === turn) state.turn = undefined
      return false
    }

    function leave(state) {
      if (!state.registered) return undefined
      state.registered = false
      return cairn("coordination", "SessionEnd", state.id, { cwd: state.cwd, turn_id: state.turn?.id })
    }

    const handlers = {
      prompt: async event => {
        const state = await session(event.sessionID)
        if (state) state.prompts = [...state.prompts, { id: event.messageID, text: event.prompt?.text ?? "", delivery: event.delivery }].slice(-16)
      },

      // Before each model step. Context added here is stored in the session
      // history ahead of the step's input, like a Claude hook's additional context.
      step: async event => {
        const state = await session(event.sessionID)
        if (!state || closing) return
        const ready = state.prompts.filter(p => event.first || p.delivery === "steer")
        state.prompts = state.prompts.filter(p => !ready.includes(p))
        // A turn exists from its first step, so an event that ends it before it starts finds it.
        const previous = state.turn
        const turn = event.first || !previous
          ? state.turn = { id: ready[0]?.id ?? "turn_" + randomUUID().replaceAll("-", ""), continuations: 0, admitted: false, ended: false }
          : previous
        const parts = await Promise.all([
          enqueue(state, "turns", () => turn === previous ? refresh(state, turn) : admit(state, turn, previous)),
          (async () => {
            if (!commands.memory || !(ready.length || state.compacted) || await memoryDisabled(state.cwd)) return ""
            const prompt = ready.map(p => p.text).filter(Boolean).join("\n\n")
            if (prompt) state.lastPrompt = prompt
            const startup = !state.started || state.compacted
            const source = !startup ? undefined : state.compacted ? "compact" : await hasHistory(state.id) ? "resume" : "startup"
            state.started = true
            state.compacted = false
            return contextOf(await (startup
              ? recall(state, "SessionStart", { source, prompt: prompt || state.lastPrompt })
              : recall(state, "UserPromptSubmit", { prompt })))
          })(),
        ])
        const text = parts.filter(Boolean).join("\n\n")
        // Without a description the context stays out of the transcript, like hook context in other harnesses.
        if (text) event.messages.push({ text })
      },

      // The session would go idle. An inbox item returned here continues the execution.
      idle: async event => {
        const state = sessions.get(event.sessionID)
        const turn = state?.turn
        if (!turn || closing) return
        await enqueue(state, "turns", async () => { if (!turn.ended && !await end(state, turn, true)) await capture(state, "SessionEnd") })
      },

      model: async event => {
        if (event.kind !== "primary" || !event.model) return
        const state = await session(event.sessionID)
        if (state) state.model = `${event.model.providerID}/${event.model.id}`
      },

      compaction: async event => {
        const state = await session(event.sessionID)
        if (!state) return
        state.marker = randomUUID()
        if (commands.memory) state.compacted = true
        // Read the dialogue before OpenCode replaces it; the capture itself runs on.
        await Promise.race([capture(state, "PreCompact"), delay(DIALOGUE_WAIT_MS)])
      },

      // Before a tool the package server offers runs. Asks OpenCode's
      // permission system under the table's adapter action with the calling
      // agent's rules and the collection resource, so saved approvals still
      // match. A refusal propagates so OpenCode blocks the tool. A tool of
      // this server that is not in the table is refused; anything else is
      // not this server's and is left alone. Registered only when the
      // server itself is registered, so the check is never missing.
      permitTool: async event => {
        if (!mcpServerName) return
        const prefix = mcpServerName + "_"
        if (typeof event.tool !== "string" || !event.tool.startsWith(prefix)) return
        const bare = event.tool.slice(prefix.length)
        // The native adapter spelling and unrelated tools do not name this
        // server's tools and are left alone; a name in this server's own
        // tool namespace that the table does not list is refused.
        if (!CAIRN_MCP_TOOLS.has(bare)) {
          if (!bare.startsWith("cairn_")) return
          throw new Error("Cairn: refusing unlisted tool " + event.tool)
        }
        const ask = { action: bare, resources: [collection], sessionID: event.sessionID }
        if (typeof event.agent === "string") ask.agent = event.agent
        if (typeof event.messageID === "string" && typeof event.id === "string")
          ask.source = { type: "tool", messageID: event.messageID, id: event.id }
        try {
          await ctx.permission.assert(ask)
        } catch (error) {
          warn("permission check refused " + bare, error)
          throw error
        }
      },

      // Before the package server's search runs. Adds recent-file hints to a
      // fresh search and repeats the exact entities sent for a retry or later
      // page: the request the server returned keeps the hints it was sealed
      // with, so later file reads cannot change the repeated search. Explicit
      // hints (including []) always win and are remembered under a declared
      // ID. A retry from another session or with an unknown ID runs without
      // hints instead of reusing another search's. Only the bound search tool
      // is hinted; the native spelling keeps its own path.
      hintsBefore: async event => {
        if (!searchToolName || event.tool !== searchToolName) return
        if (routeClaims.get("memory") !== claim) return
        const args = event.input
        if (!args || typeof args !== "object") return
        pruneHints(Date.now())
        if (args.entities !== undefined) {
          // Explicit hints always win; remember them under a declared request
          // ID so a later call that drops them still repeats the same search.
          if (typeof args.request_id === "string") rememberSearchHints(args.request_id, event.sessionID, args.entities)
          return
        }
        if (typeof args.request_id === "string") {
          // A retry or later page repeats the sealed hints and never gains
          // new ones as more files are read. An unknown ID, or one sealed
          // for another session, is left alone.
          const entry = args.request_id ? rememberedSearches.get(args.request_id) : undefined
          if (entry && entry.session === event.sessionID)
            args.entities = entry.entities.map(found => ({ ...found }))
          return
        }
        if (args.browse || (args.offset !== undefined && args.offset !== 0)) return
        const files = recentFiles.get(event.sessionID)
        if (!files?.size) return
        args.entities = [...files.keys()].map(name => ({ kind: "file", name }))
      },

      tool: async event => {
        // Observations feed only the package route's hints.
        if (packaged && routeClaims.get("memory") === claim) {
          noteFileReads(event)
          if (searchToolName && event.tool === searchToolName) {
            // Learn the exact entities sent under the request the server
            // returned, preferring what was sent over what the reply echoes.
            // An explicitly sent list (including []) always counts as sent;
            // otherwise only a non-empty sealed list is learned.
            const found = findSearchHints(event.result, 5)
            const sent = event.input?.entities
            if (found && found.request_id && event.sessionID) {
              if (sent !== undefined
                ? Array.isArray(sent) && sent.length <= 64 && sent.every(isHintEntry)
                : validHintEntities(found.query_entities))
                rememberSearchHints(found.request_id, event.sessionID,
                  sent !== undefined ? sent : found.query_entities)
            }
          }
        }
        const state = sessions.get(event.sessionID)
        if (!state || closing) return
        if (state.turn) state.cue = true
        if (!commands.memory) return
        if (event.status === "error")
          return observe(state, "PostToolUseFailure", { error: String(event.error?.message ?? event.error ?? "").slice(0, 4096) })
        const name = FILE_TOOLS[event.tool]
        const input = event.input ?? {}
        const path = input.path ?? input.filePath
        if (!name || typeof path !== "string" || !path) return
        if (event.tool === "read" && !["text", "media"].includes(event.result?.output?.type)) return
        observe(state, "PostToolUse", { tool_name: name, tool_input: { file_path: isAbsolute(path) ? path : resolve(state.cwd, path) } })
      },

      // Runs when the event arrives, without waiting for other sessions. The turn that the
      // event ends is fixed now; the session's next turn starts after its settlement.
      event: event => {
        const id = event?.data?.sessionID
        const state = id && sessions.get(id)
        if (event.type === "session.deleted") children.delete(id)
        if (!state) return
        if (event.type === "session.deleted") {
          // Kept until it has left, so that a stop waits for the leave.
          void enqueue(state, "turns", () => leave(state)).then(() => { if (sessions.get(id) === state) sessions.delete(id) })
          return
        }
        // The idle hook does not run after an interrupted or failed execution.
        const turn = state.turn
        if (!turn || turn.ended) return
        void capture(state, "SessionEnd")
        if (turn.admitted) return void enqueue(state, "turns", () => end(state, turn, false))
        turn.ended = true
        if (state.turn === turn) state.turn = undefined
      },
    }

    const guard = (name, handler) => async input => {
      try { await handler(input) } catch (error) { warn(name + " hook failed", error) }
    }
    // One failed registration must not disable the others.
    const register = async (name, add) => {
      try { await add() } catch (error) { warn("could not register " + name, error) }
    }
    await register("session.prompt", () => ctx.session.hook("prompt", guard("prompt", handlers.prompt)))
    await register("session.experimental.step", () => ctx.session.hook("experimental.step", guard("step", handlers.step)))
    await register("session.experimental.idle", () => ctx.session.hook("experimental.idle", guard("idle", handlers.idle)))
    await register("session.compaction", () => ctx.session.hook("compaction", guard("compaction", handlers.compaction)))
    if (commands.coordination)
      await register("session.experimental.model.resolve",
        () => ctx.session.hook("experimental.model.resolve", guard("model", handlers.model)))
    await register("tool.execute.after", () => ctx.tool.hook("execute.after", guard("tool", handlers.tool)))
    // The permit handler stays unguarded on purpose: a refusal must reach
    // OpenCode and block the tool instead of being warned away. It is
    // installed only on the package route, and the tool server only after
    // it: no check, no tools. Without the check the user gets one warning
    // and no Cairn tools, while recall and capture keep working.
    if (packaged) {
      if (ctx.permission) {
        try {
          await ctx.tool.hook("execute.before", handlers.permitTool)
          permitInstalled = true
        } catch (error) {
          warn("Cairn tools disabled: could not install the permission check; recall and capture continue without the tool server", error)
        }
      } else {
        warn("Cairn tools disabled: the host has no permission API; recall and capture continue without the tool server")
      }
    }
    // The package's tool server, offered under the shared server name with
    // code mode off so its replies stay model-readable text. Only the package
    // route has an mcpCommand; the staged route keeps its own tool files.
    if (packaged && permitInstalled && ctx.mcp) {
      const command = [...packaged.mcpCommand]
      try {
        await ctx.mcp.transform(async servers => {
          await servers.set(CAIRN_SERVER, { type: "local", command, codemode: false })
          mcpServerName = await boundServerName(servers, command)
          searchToolName = mcpServerName + "_cairn_search"
        })
      } catch (error) {
        mcpServerName = ""
        searchToolName = ""
        warn("Cairn tools disabled: could not register the tool server; recall and capture continue without it", error)
      }
    } else if (packaged && permitInstalled) {
      warn("Cairn tools disabled: the host has no tool server API; recall and capture continue without the tool server")
    }
    // Recent-file hints name only the bound package search tool, so the
    // staged route keeps working exactly as before.
    if (packaged && searchToolName)
      await register("tool.execute.before.hints", () => ctx.tool.hook("execute.before", guard("hints", handlers.hintsBefore)))

    let events
    await register("event.subscribe", async () => {
      events = ctx.event.subscribe({ types: ["session.execution.failed", "session.execution.interrupted",
        "session.deleted"] })[Symbol.asyncIterator]()
      void (async () => {
        try {
          for (let next = await events.next(); !next.done && listening; next = await events.next()) {
            try { handlers.event(next.value) } catch (error) { warn("event hook failed", error) }
          }
        } catch (error) {
          if (!closing) warn("event stream ended", error)
        }
      })()
    })

    // The server stops. Every event that arrived has its work queued; each session leaves
    // after its turn settles, and every capture has its input before the plugin returns.
    return async () => {
      closing = true
      stop()
      // Let events that have already arrived reach their sessions, then stop listening.
      await new Promise(done => setTimeout(done, 0))
      listening = false
      try { await events?.return?.() } catch {}
      await Promise.all([...sessions.values()].map(state => enqueue(state, "turns", () => leave(state))))
      await Promise.all([...starting])
      sessions.clear()
    }
  },
}
