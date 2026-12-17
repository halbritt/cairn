// Cairn for OpenCode 2: automatic recall, selected capture and inbox delivery.
//
// Plain JavaScript with no dependencies. The shared Go lifecycle program does
// the work; this file maps OpenCode 2 plugin hooks onto the Go hook events.
// Every Go call goes through cairn() below. A Cairn failure is logged and never
// blocks or fails the OpenCode session.
import { spawn } from "node:child_process"
import { randomUUID } from "node:crypto"
import { access, readFile } from "node:fs/promises"
import { basename, isAbsolute, join, resolve } from "node:path"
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
const MAX_SESSIONS = 128 // idle owner sessions, least recently used first out
const MAX_CHILDREN = 1024 // subagent sessions remembered so they are not looked up again
const MAX_CONTINUATIONS = 3 // inbox continuations admitted at one turn's end
const DIALOGUE_MESSAGES = 64
const DIALOGUE_BYTES = 24000
const FILE_TOOLS = { read: "Read", edit: "Edit", write: "Write" }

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

const ROLES = selectedRoles()

export default {
  // OpenCode keeps one plugin per id, so each staged copy needs its own.
  id: ROLES.length === 1 ? "cairn.opencode." + ROLES[0] : "cairn.opencode",
  async setup(ctx) {
    const commands = {}
    for (const role of ROLES) {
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
          return finish(undefined, "could not start: " + (error?.message ?? error))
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
        child.on("error", error => finish(undefined, "could not start: " + error.message))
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

      tool: async event => {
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
