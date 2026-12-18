// Cairn for OpenCode 2: automatic recall, selected capture and inbox delivery.
//
// Plain JavaScript with no dependencies. The shared Go lifecycle program does
// the work; this file maps OpenCode 2 plugin hooks onto the Go hook events.
// Every Go call goes through cairn() below. A Cairn failure is logged and never
// blocks or fails the OpenCode session.
//
// Two routes use this file. The staged route copies it to plugins/cairn-lifecycle.ts
// and plugins/cairn-coordination.ts, one role each, with their own configuration
// files. The installed package keeps it beside cairn.json: one hook command runs
// memory and coordination for each event, and the package also registers Cairn's
// tool server behind OpenCode's permission check and adds recent-file search hints.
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
// OpenCode stops its server's process group when a one-shot run ends. Saving notes and
// leaving run in their own process group so that this stop does not cut them off.
const DETACHED = new Set(["PreCompact", "SessionEnd"])
const MAX_REPLY = 1024 * 1024
const DIALOGUE_WAIT_MS = 5000 // compaction waits this long for the dialogue to be read
const RECALL_WAIT_MS = 20000 // a model step waits this long for earlier recall and file hints, then skips recall
const TOOL_WAIT_MS = 2000 // package route: a step waits this long for the hook calls of finished tools
const MAX_SESSIONS = 128 // idle owner sessions, least recently used first out
const MAX_CHILDREN = 1024 // subagent sessions remembered so they are not looked up again
const MAX_CONTINUATIONS = 3 // inbox continuations admitted at one turn's end
const DIALOGUE_MESSAGES = 64
const DIALOGUE_BYTES = 24000
const FILE_TOOLS = { read: "Read", edit: "Edit", write: "Write" }

// The installed package: one configuration beside this file, one hook command per event.
const PACKAGE_CONFIG = "cairn.json"
// Seconds per hook call, the hook's own table (internal/pluginpkg codeEvents): a turn
// start runs recall and inbox handling, and captures save notes.
const PACKAGE_SECONDS = {
  SessionStart: 30, UserPromptSubmit: 30, PostToolUse: 30, PostToolUseFailure: 30,
  TurnStart: 35, TurnEnd: 30, PreCompact: 150, Stop: 150, SessionEnd: 30,
}
const PACKAGE_DETACHED = new Set(["PreCompact", "Stop", "SessionEnd"])
const STAGED_IDS = new Set(["cairn.opencode.memory", "cairn.opencode.coordination"])
// The package registers Cairn's tool server under this name; OpenCode marks each of
// its tools with this namespace. Every tool the server offers asks OpenCode's
// permission system under its own name, the action the native adapter uses, so
// existing deny, ask and allow rules keep their meaning. Any other tool of the
// server is refused.
const SERVER = "cairn"
const SERVER_TOOLS = new Set([
  "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember", "cairn_prepare_note", "cairn_edit",
  "cairn_history", "cairn_assessments", "cairn_assess", "cairn_client_info", "cairn_agents", "cairn_send",
  "cairn_inbox", "cairn_ack", "cairn_complete", "cairn_renew", "cairn_event_status", "cairn_campaign",
  "cairn_dispatch_status", "cairn_documentarian_status", "cairn_documentarian_propose",
  "cairn_documentarian_claim", "cairn_documentarian_apply",
])
const HINT_TOOLS = new Set(["read", "edit", "write", "grep", "glob"])
const MAX_RECENT_FILES = 16 // per session
const MAX_RECENT_SESSIONS = 128
const MAX_SEARCHES = 256 // remembered searches with their automatic hints
const HINT_LIFETIME_MS = 15 * 60 * 1000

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

function delay(ms, value) {
  return new Promise(done => setTimeout(done, ms, value).unref?.())
}

function contextOf(reply) {
  const text = reply?.hookSpecificOutput?.additionalContext
  return typeof text === "string" ? text : ""
}

function validArgv(argv) {
  return Array.isArray(argv) && argv.length > 0 && argv.every(word => typeof word === "string" && word && !word.includes("\0")) &&
    isAbsolute(argv[0])
}

// The renderer's rule (internal/pluginpkg validCollection): white space is what
// JavaScript trims plus U+0085, which Go also trims.
function validCollection(value) {
  if (typeof value !== "string") return false
  const bare = value.replace(/^[\s\u0085]+|[\s\u0085]+$/gu, "")
  return bare !== "" && bare !== "*" && Buffer.byteLength(value) <= 256 && !/[\0\uD800-\uDFFF]/u.test(value)
}

// The package's configuration, cairn.json beside this file. Undefined, after one
// warning, when it is missing or unusable: Cairn is then off.
async function loadPackage() {
  let config
  try {
    config = JSON.parse(await readFile(fileURLToPath(new URL("./" + PACKAGE_CONFIG, import.meta.url)), "utf8"))
  } catch (error) {
    warn("recall, capture, inbox delivery and tools are off because " + PACKAGE_CONFIG + " could not be read", error)
    return undefined
  }
  if (!validArgv(config?.mcpCommand) || !validArgv(config?.hookCommand) || !validCollection(config?.collection)) {
    warn("recall, capture, inbox delivery and tools are off because " + PACKAGE_CONFIG + " needs mcpCommand and " +
      "hookCommand, each starting with an absolute path, and the collection name")
    return undefined
  }
  return { mcpCommand: config.mcpCommand, hookCommand: config.hookCommand, collection: config.collection }
}

// Paths that a successful file tool read, wrote or listed.
function observedPaths(event) {
  const input = event.input
  const output = event.result?.output
  switch (event.tool) {
    case "read":
      return output?.type === "text" || output?.type === "media" ? [input?.path] : []
    case "edit":
    case "write":
      return [input?.path ?? input?.filePath]
    default:
      if (!Array.isArray(output)) return []
      return output.flatMap(match => {
        const entry = event.tool === "grep" ? match?.entry : match
        return entry?.type === "file" ? [entry.path] : []
      })
  }
}

function containedFile(workspace, path) {
  if (typeof path !== "string" || !path || /[\p{Cc}\uD800-\uDFFF]/u.test(path)) return undefined
  const name = relative(workspace, resolve(workspace, path)).split(sep).join("/")
  if (!name || name === ".." || name.startsWith("../") || isAbsolute(name) || name.trim() !== name ||
      Buffer.byteLength(name) > 512 || /[\\:\p{Cc}\uD800-\uDFFF]/u.test(name)) return undefined
  return name
}

// The request ID in a search result, whether OpenCode passes it parsed or as text.
function requestIdOf(result) {
  const texts = Array.isArray(result?.content) ? result.content.map(part => part?.text) : []
  for (let value of [result?.output, ...texts]) {
    if (typeof value === "string") try { value = JSON.parse(value) } catch { continue }
    const id = value?.request_id
    if (typeof id === "string" && id && id.length <= 240) return id
  }
  return undefined
}

// A map that drops its oldest entries beyond the limit and entries older than the hint lifetime.
function boundedMap(limit) {
  const entries = new Map()
  return {
    get(key, now) {
      const entry = entries.get(key)
      if (!entry || now - entry.at >= HINT_LIFETIME_MS) { entries.delete(key); return undefined }
      return entry.value
    },
    set(key, value, now) {
      entries.delete(key)
      entries.set(key, { value, at: now })
      while (entries.size > limit) entries.delete(entries.keys().next().value)
    },
    delete: key => entries.delete(key),
  }
}

const ROLES = selectedRoles()

const route = {
  // packageEntry: true when the package's entry point loaded this file.
  async setup(ctx, packageEntry) {
    const packaged = packageEntry ? await loadPackage() : undefined
    if (packageEntry && !packaged) return
    const commands = packaged ? { memory: {}, coordination: {} } : {}
    if (!packaged) for (const role of ROLES) {
      const loaded = await loadCommands(role)
      if (loaded) commands[role] = loaded
    }
    if (!commands.memory && !commands.coordination) return
    const directory = ctx.location?.directory
    const project = ctx.location?.project?.directory
    const sessions = new Map() // owner session ID -> session, least recently used first
    const lookups = new Map() // session ID -> lookup in progress
    const children = new Set() // subagent session IDs
    const starting = new Set() // captures not yet handed to their own process
    let closing = false
    const hookFaults = new Set() // package route: faults named since the last hook call that worked
    let listening = true
    let pruning
    let stop
    const stopping = new Promise(done => { stop = done })

    // The one place that runs the Go lifecycle program. It resolves to the
    // parsed reply, or undefined when the event is not selected or fails.
    // `handed` runs once the command has its whole input, or has failed.
    // On the package route the role is not passed: the hook command runs both for the event.
    function cairn(role, event, sessionID, fields = {}, handed = () => {}) {
      const argv = packaged ? [...packaged.hookCommand, "--event", event] : commands[role]?.[event]
      if (!argv) { handed(); return Promise.resolve(undefined) }
      const detached = (packaged ? PACKAGE_DETACHED : DETACHED).has(event)
      const seconds = packaged ? PACKAGE_SECONDS[event] ?? 30 : EVENTS[role][event]
      const label = packaged ? "hook " + event : role + " " + event
      const input = JSON.stringify({ session_id: sessionID, cwd: fields.cwd ?? directory, hook_event_name: event,
        ...(packaged || role === "coordination" ? { host_pid: process.pid } : {}), ...fields })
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
          // The package's hook command serves every event: each fault is named once,
          // and again only after a call worked in between.
          if (problem && (!packaged || !hookFaults.has(problem)))
            warn(`${label} ${problem}` + (packaged ? "; this is not repeated until a hook call works" : ""),
              stderr.trim() || undefined)
          if (packaged) problem ? hookFaults.add(problem) : hookFaults.clear()
          done(reply)
        }
        const failed = error => finish(undefined, "could not start: " + (error?.message ?? error))
        let child
        try {
          // Bun honors `detached` for spawn but not for execFile.
          child = spawn(argv[0], argv.slice(1), { stdio: ["pipe", "pipe", "pipe"], detached })
        } catch (error) {
          return failed(error)
        }
        // A detached command leads its own process group; stop the whole group. Other
        // commands share OpenCode's group, so only the command itself is stopped.
        const kill = () => {
          try { detached ? process.kill(-child.pid, "SIGTERM") : child.kill("SIGTERM") } catch {}
        }
        timer = setTimeout(() => { kill(); finish(undefined, "timed out") }, seconds * 1000)
        child.stdout.setEncoding("utf8")
        child.stderr.setEncoding("utf8")
        child.stdout.on("data", chunk => {
          stdout += chunk
          if (stdout.length > MAX_REPLY) { kill(); finish(undefined, "reply too large") }
        })
        child.stderr.on("data", chunk => { if (stderr.length < 4096) stderr += chunk })
        child.on("error", failed)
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
          turns: Promise.resolve(), memory: Promise.resolve(), captures: Promise.resolve(), tools: Promise.resolve(),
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
        const name = packaged && event === "SessionEnd" ? "Stop" : event
        const reply = await cairn("memory", name, state.id, { cwd: state.cwd, messages: await snapshot }, handed)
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

    async function hasHistory(id) {
      try {
        return (await ctx.session.context({ sessionID: id })).some(m => m?.type === "user" || m?.type === "assistant")
      } catch { return false }
    }

    // In the session's turn queue: starts a turn that its first step created.
    async function admit(state, turn, previous, attached = {}) {
      // An earlier turn that never ended is not ended later by a late event.
      if (previous) previous.ended = true
      // Interrupted while it waited: nothing to start or settle.
      if (turn.ended) return ""
      turn.admitted = true
      const marker = state.marker
      state.marker = undefined
      state.cue = packaged ? "" : false
      if (!commands.coordination) return ""
      const reply = await cairn("coordination", "TurnStart", state.id, { cwd: state.cwd, model: await model(state),
        turn_id: turn.id, ...(marker ? { source: "compact", compaction_marker: marker } : {}), ...attached })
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

    // Package route: the recall a step asks for, decided as the staged route decides it.
    async function recallFor(state, ready) {
      if (!(ready.length || state.compacted) || await memoryDisabled(state.cwd)) return undefined
      const prompt = ready.map(p => p.text).filter(Boolean).join("\n\n")
      if (prompt) state.lastPrompt = prompt
      const startup = !state.started || state.compacted
      const source = !startup ? undefined : state.compacted ? "compact" : await hasHistory(state.id) ? "resume" : "startup"
      state.started = true
      state.compacted = false
      return startup ? { hook_event_name: "SessionStart", source, prompt: prompt || state.lastPrompt }
        : { hook_event_name: "UserPromptSubmit", prompt }
    }

    // Package route: one hook call for the step, in the session's turn queue. A turn start
    // carries the recall it is due; a later step sends a recall alone, or a documentarian's
    // refresh after compaction with the recall attached. The hook calls of finished tools
    // bring waiting-work cues, added here; the step waits for them briefly, never for its recall.
    async function packageStep(state, turn, previous, ready) {
      const recall = await recallFor(state, ready)
      const queued = Date.now()
      return enqueue(state, "turns", async () => {
        let due = recall
        if (recall && Date.now() - queued > RECALL_WAIT_MS) {
          due = undefined
          warn("recall skipped because earlier turn work for this session is still running")
        }
        await Promise.race([state.tools, delay(TOOL_WAIT_MS)])
        const alone = async () => due ? contextOf(await cairn("memory", due.hook_event_name, state.id, { cwd: state.cwd, ...due })) : ""
        if (turn !== previous) {
          const text = await admit(state, turn, previous, due ? { recall: due } : {})
          // A turn interrupted while it waited is not started, but its recall still runs.
          return turn.admitted ? text : alone()
        }
        let marker
        if (!turn.ended && state.marker) {
          marker = state.marker
          state.marker = undefined
          if (state.editorial)
            return contextOf(await cairn("coordination", "TurnStart", state.id, { cwd: state.cwd, turn_id: turn.id,
              source: "compact", compaction_marker: marker, documentarian_refresh: "1", ...(due ? { recall: due } : {}) }))
        }
        const parts = []
        if (!turn.ended && !marker) {
          parts.push(state.cue)
          state.cue = ""
        }
        parts.push(await alone())
        return parts.filter(Boolean).join("\n\n")
      })
    }

    // Package route: one hook call per finished tool, in the session's tool queue. Memory
    // observes file tools and failures; coordination may answer with a waiting-work cue,
    // which a later step of the same turn adds.
    async function packageTool(state, event) {
      const turn = state.turn
      const failed = event.status === "error"
      const input = event.input ?? {}
      const path = input.path ?? input.filePath
      const file = !failed && FILE_TOOLS[event.tool] && typeof path === "string" && path &&
        (event.tool !== "read" || ["text", "media"].includes(event.result?.output?.type))
      const observed = (failed || file) && !await memoryDisabled(state.cwd)
      if (failed ? !observed : !observed && !turn) return
      const fields = failed ? { error: String(event.error?.message ?? event.error ?? "").slice(0, 4096) }
        : observed ? { tool_name: FILE_TOOLS[event.tool], tool_input: { file_path: isAbsolute(path) ? path : resolve(state.cwd, path) } }
        : {}
      void enqueue(state, "tools", async () => {
        const text = contextOf(await cairn("memory", failed ? "PostToolUseFailure" : "PostToolUse", state.id,
          { cwd: state.cwd, ...(turn ? { turn_id: turn.id } : {}), ...fields }))
        if (text && turn && state.turn === turn && !turn.ended) state.cue = state.cue ? state.cue + "\n\n" + text : text
      })
    }

    // Package route: recent-file hints for Cairn's search tool. Explicit entities always
    // win. A fresh first page gets the session's recent files. A retry with a request ID
    // gets the hints that request succeeded with in the same session, or none when they
    // are no longer remembered. A later page and browsing get none: which first page a
    // later page continues is not known.
    const workspace = isAbsolute(directory ?? "") ? resolve(directory) : undefined
    const recentFiles = new Map() // session ID -> Map(file name -> time), least recently used first
    const searches = boundedMap(MAX_SEARCHES) // session and request ID -> hints
    const calls = boundedMap(MAX_SEARCHES) // search call ID -> what to remember when it succeeds
    let hintFault = false
    function hints(handler, event) {
      try { handler(event) } catch (error) {
        hintFault = true
        warn("recent-file hints are off after a fault", error)
      }
    }

    function recentFor(sessionID, now) {
      const files = recentFiles.get(sessionID)
      for (const [name, at] of files ?? []) if (now - at >= HINT_LIFETIME_MS) files.delete(name)
      return files?.size ? [...files.keys()].map(name => ({ kind: "file", name })) : undefined
    }

    function hintBefore(event) {
      const args = event.input
      if (hintFault || typeof event.id !== "string" || !args || typeof args !== "object" || Array.isArray(args) ||
          args.entities !== undefined || args.browse) return
      const now = Date.now()
      const added = args.request_id !== undefined ? searches.get(event.sessionID + " request " + args.request_id, now)
        : args.offset === undefined || args.offset === 0 ? recentFor(event.sessionID, now) : undefined
      if (!added) return
      args.entities = added
      calls.set(event.id, { session: event.sessionID, added }, now)
    }

    function hintAfter(event) {
      if (hintFault) return
      const now = Date.now()
      if (event.info?.options?.namespace === SERVER && event.info?.name === "cairn_search") {
        const call = calls.get(event.id, now)
        calls.delete(event.id)
        // Only a search that returned a request ID is remembered.
        const id = event.status === "completed" ? requestIdOf(event.result) : undefined
        if (call && id) searches.set(call.session + " request " + id, call.added, now)
        return
      }
      if (event.status !== "completed" || !HINT_TOOLS.has(event.tool) || !workspace || workspace === parse(workspace).root) return
      const session = event.sessionID
      if (typeof session !== "string" || !session || Buffer.byteLength(session) > 240) return
      const names = new Set(observedPaths(event).map(path => containedFile(workspace, path)).filter(Boolean))
      if (!names.size) return
      const files = recentFiles.get(session) ?? new Map()
      for (const name of names) {
        files.delete(name)
        files.set(name, now)
      }
      while (files.size > MAX_RECENT_FILES) files.delete(files.keys().next().value)
      recentFiles.delete(session)
      recentFiles.set(session, files)
      while (recentFiles.size > MAX_RECENT_SESSIONS) recentFiles.delete(recentFiles.keys().next().value)
    }

    // Package route: runs before every tool, and throws to refuse one. A tool of Cairn's
    // server runs only after OpenCode's permission system allowed it, with the action,
    // resource and saved-approval scope that the native adapter asks with.
    let permissionFault = false
    async function permit(event) {
      const info = event?.info
      if (info?.options?.namespace !== SERVER) return
      if (!SERVER_TOOLS.has(info.name)) throw new Error(`Cairn refused ${info.name}: it has no permission rule in this plugin`)
      try {
        await ctx.permission.assert({ action: info.name, resources: [packaged.collection], save: [packaged.collection],
          metadata: {}, sessionID: event.sessionID, agent: event.agent,
          source: { type: "tool", messageID: event.messageID, id: event.id } })
      } catch (error) {
        // A refusal by a rule or by the user is OpenCode's own tagged error; anything else is a fault.
        if (typeof error?._tag !== "string" && !permissionFault) {
          permissionFault = true
          warn("tools are refused because the permission check failed", error)
        }
        throw error
      }
      if (info.name === "cairn_search") hints(hintBefore, event)
    }

    // Package route: the permission check is installed first; the tool server is
    // registered only when that worked.
    async function publishTools() {
      if (typeof ctx.permission?.assert !== "function" || typeof ctx.mcp?.transform !== "function")
        return warn("tools are off because this OpenCode has no permission check that the plugin can use")
      try {
        await ctx.tool.hook("execute.before", permit)
      } catch (error) {
        return warn("tools are off because the permission check could not be installed", error)
      }
      try {
        // OpenCode ignores what this callback returns, so the server is set before it returns.
        await ctx.mcp.transform(servers => {
          void Promise.resolve(servers.set(SERVER, { type: "local", command: packaged.mcpCommand, codemode: false }))
            .catch(error => warn("tools may be missing because the tool server was not registered", error))
        })
      } catch (error) {
        warn("tools may be missing because the tool server was not registered", error)
      }
    }

    // Package route: the install command removes the staged copies; if some remain, say so once.
    let stagedChecked = false
    async function checkStaged() {
      if (stagedChecked) return
      stagedChecked = true
      try {
        const listed = await ctx.plugin?.list?.()
        if ((listed?.data ?? listed ?? []).some(plugin => STAGED_IDS.has(plugin?.id)))
          warn("the staged Cairn plugins (plugins/cairn-lifecycle and plugins/cairn-coordination) are also loaded; " +
            "remove them so that each event runs once")
      } catch {}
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
        if (packaged) {
          void checkStaged()
          const text = await packageStep(state, turn, previous, ready)
          if (text) event.messages.push({ text })
          return
        }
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

      tool: async event => {
        const state = sessions.get(event.sessionID)
        if (!state || closing) return
        if (packaged) return packageTool(state, event)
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
    if (!packaged) await register("tool.execute.after", () => ctx.tool.hook("execute.after", guard("tool", handlers.tool)))
    else if (typeof ctx.tool?.hook !== "function") warn("tools, file hints and tool observations are off because this OpenCode has no tool hooks")
    else {
      const after = guard("tool", handlers.tool)
      await register("tool.execute.after", () => ctx.tool.hook("execute.after", async event => {
        hints(hintAfter, event)
        await after(event)
      }))
      await publishTools()
    }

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

export default {
  // OpenCode keeps one plugin per id, so each staged copy needs its own.
  id: ROLES.length === 1 ? "cairn.opencode." + ROLES[0] : "cairn.opencode",
  setup: ctx => route.setup(ctx, false),
}

// The installed package's entry point (package.js, which the renderer writes) selects
// the package route, configured by cairn.json beside this file.
export const packagePlugin = { id: "cairn.opencode", setup: ctx => route.setup(ctx, true) }
