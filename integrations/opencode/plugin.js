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
const RECALL_WAIT_MS = 20000 // a model step waits this long for earlier memory work, then skips recall
const MAX_SESSIONS = 128 // owner sessions, least recently used first out
const MAX_CHILDREN = 1024 // subagent sessions remembered so they are not looked up again
const SHUTDOWN_WAIT_MS = 2000 // end-of-turn work the server stop waits for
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

function contextOf(reply) {
  const text = reply?.hookSpecificOutput?.additionalContext
  return typeof text === "string" ? text : ""
}

function delay(ms, value) {
  return new Promise(done => setTimeout(done, ms, value).unref?.())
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
    const sessions = new Map() // session ID -> Promise<state | undefined>
    const prompts = new Map() // session ID -> prompts not yet delivered to the model
    const queues = new Map() // session ID -> tail of serialized memory work
    const models = new Map() // session ID -> model of its last primary request
    const children = new Set() // subagent session IDs
    const ending = new Set() // end-of-turn work in progress
    let closing = false

    // The one place that runs the Go lifecycle program. It resolves to the
    // parsed reply, or undefined when the event is not selected or fails.
    function cairn(role, event, sessionID, fields = {}) {
      const argv = commands[role]?.[event]
      if (!argv) return Promise.resolve(undefined)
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
        // A detached command leads its own process group; stop the whole group.
        const stop = () => {
          try { DETACHED.has(event) ? process.kill(-child.pid, "SIGTERM") : child.kill("SIGTERM") } catch {}
        }
        timer = setTimeout(() => { stop(); finish(undefined, "timed out") }, EVENTS[role][event] * 1000)
        child.stdout.setEncoding("utf8")
        child.stderr.setEncoding("utf8")
        child.stdout.on("data", chunk => {
          stdout += chunk
          if (stdout.length > MAX_REPLY) { stop(); finish(undefined, "reply too large") }
        })
        child.stderr.on("data", chunk => { if (stderr.length < 4096) stderr += chunk })
        child.on("error", error => finish(undefined, "could not start: " + error.message))
        child.on("close", (code, signal) => {
          if (code !== 0) return finish(undefined, signal ? "stopped by " + signal : "exited with status " + code)
          try { finish(JSON.parse(stdout || "{}")) } catch { finish(undefined, "returned invalid JSON") }
        })
        child.stdin.on("error", () => {})
        child.stdin.end(input)
      })
    }

    function enqueue(id, job) {
      const next = (queues.get(id) ?? Promise.resolve()).then(job).catch(error => warn("memory work failed", error))
      queues.set(id, next)
      void next.finally(() => { if (queues.get(id) === next) queues.delete(id) })
      return next
    }

    async function memoryDisabled(cwd) {
      if (!commands.memory || process.env.CAIRN_LIFECYCLE_DISABLED === "1" || process.env.CAIRN_LIFECYCLE_CHILD === "1") return true
      for (const root of new Set([cwd, project].filter(Boolean))) {
        try { await access(join(root, ".cairn-no-memory")); return true } catch {}
      }
      return false
    }

    // Keep the most recently used entries of a Map or Set.
    function touch(store, key, value) {
      store.delete(key)
      store instanceof Set ? store.add(key) : store.set(key, value)
      while (store.size > (store === children ? MAX_CHILDREN : MAX_SESSIONS)) store.delete(store.keys().next().value)
    }

    // Owner-facing sessions only: subagent sessions get no Cairn context and are
    // remembered apart, so many subagents cannot push out an active session.
    function session(id) {
      if (children.has(id)) return Promise.resolve(undefined)
      let state = sessions.get(id)
      if (!state) {
        state = ctx.session.get({ sessionID: id }).then(info => {
          if (!info?.parentID) return {
            cwd: info?.location?.directory ?? directory, started: false, compacted: false, lastPrompt: "",
            turn: undefined, marker: undefined, editorial: false, cue: false, continuations: 0, registered: false,
          }
          if (sessions.get(id) === state) sessions.delete(id)
          prompts.delete(id)
          touch(children, id)
          return undefined
        }, error => { if (sessions.get(id) === state) sessions.delete(id); throw error })
      }
      touch(sessions, id, state)
      return state
    }

    // A session this plugin already follows, without looking up a new one.
    function known(id) {
      const state = sessions.get(id)
      if (state) touch(sessions, id, state)
      return state?.catch(() => undefined) ?? Promise.resolve(undefined)
    }

    // A session without its own model runs on a default that is resolved after this step,
    // so a new session reports its model from its second turn.
    async function model(id, state) {
      try {
        const info = await ctx.session.get({ sessionID: id })
        if (info?.location?.directory) state.cwd = info.location.directory
        if (info?.model) return `${info.model.providerID}/${info.model.id}`
      } catch {}
      return models.get(id) ?? ""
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

    // A snapshot taken by the caller keeps the dialogue from before a compaction.
    function capture(id, state, event, snapshot) {
      return enqueue(id, async () => {
        if (await memoryDisabled(state.cwd)) return
        const messages = await (snapshot ?? dialogue(id))
        const reply = await cairn("memory", event, id, { cwd: state.cwd, messages })
        if (typeof reply?.systemMessage === "string" && reply.systemMessage) console.info("Cairn: " + reply.systemMessage)
      })
    }

    async function recall(id, state, fields) {
      let started = false
      let skipped = false
      const work = enqueue(id, () => {
        if (skipped) return undefined
        started = true
        return cairn("memory", fields.hook_event_name, id, { cwd: state.cwd, ...fields })
      })
      const first = await Promise.race([work, delay(RECALL_WAIT_MS, delay)])
      if (first !== delay) return first
      if (started) return work
      skipped = true
      warn("recall skipped because earlier memory work for this session is still running")
      return undefined
    }

    async function hasHistory(id) {
      try {
        return (await ctx.session.context({ sessionID: id })).some(m => m?.type === "user" || m?.type === "assistant")
      } catch { return false }
    }

    // Resolves to true when an inbox item continues the execution.
    async function turnEnd(id, state, continuing) {
      const turn = state.turn
      if (!turn || !commands.coordination) return false
      const fields = { cwd: state.cwd, turn_id: turn }
      const reply = await cairn("coordination", "TurnEnd", id, fields)
      const reason = reply?.decision === "block" && typeof reply.reason === "string" ? reply.reason.trim() : ""
      if (reason && continuing && state.continuations < MAX_CONTINUATIONS && !closing) {
        try {
          // Like a Claude Stop hook that blocks: the item arrives in this execution.
          await ctx.session.synthetic({ sessionID: id, text: reason, description: "Cairn inbox" })
          state.continuations++
          return true
        } catch (error) {
          warn("could not deliver the inbox reminder", error)
        }
      }
      // The reminder cannot reach the model: the execution failed or stopped, or the
      // continuations are used up. Ending the turn again settles the delivery (Cairn
      // records processing_failed) instead of holding it against the next turn.
      if (reason) await cairn("coordination", "TurnEnd", id, fields)
      if (state.turn === turn) state.turn = undefined
      return false
    }

    async function endTurn(id, state, continuing) {
      if (await turnEnd(id, state, continuing)) return
      if (!commands.memory || !state.started) return
      // Read the dialogue now and capture in the background; the session does not wait for
      // the capture. A one-shot `opencode run` stops soon after, so take the snapshot first.
      const snapshot = dialogue(id)
      await snapshot.catch(() => undefined)
      void capture(id, state, "SessionEnd", snapshot)
    }

    // The server stop waits for end-of-turn work that has started.
    function ended(id, state, continuing) {
      const work = endTurn(id, state, continuing)
      ending.add(work)
      void work.catch(() => {}).finally(() => ending.delete(work))
      return work
    }

    const handlers = {
      prompt: async event => {
        if (children.has(event.sessionID)) return
        const pending = prompts.get(event.sessionID) ?? []
        pending.push({ id: event.messageID, text: event.prompt?.text ?? "", delivery: event.delivery })
        touch(prompts, event.sessionID, pending.slice(-16))
      },

      // Before each model step. Context added here is stored in the session
      // history ahead of the step's input, like a Claude hook's additional context.
      step: async event => {
        const id = event.sessionID
        const state = await session(id)
        if (!state || closing) return
        const pending = prompts.get(id) ?? []
        const ready = pending.filter(p => event.first || p.delivery === "steer")
        const waiting = pending.filter(p => !ready.includes(p))
        if (waiting.length) touch(prompts, id, waiting)
        else prompts.delete(id)
        const parts = []
        if (commands.coordination) {
          if (event.first || !state.turn) {
            const marker = state.marker
            state.turn = ready[0]?.id ?? "turn_" + randomUUID().replaceAll("-", "")
            state.continuations = 0
            state.cue = false
            const reply = await cairn("coordination", "TurnStart", id, { cwd: state.cwd, model: await model(id, state),
              turn_id: state.turn, ...(marker ? { source: "compact", compaction_marker: marker } : {}) })
            if (marker && state.marker === marker) state.marker = undefined
            state.registered = true
            state.editorial = reply?.cairn?.documentarian_member === true
            parts.push(contextOf(reply))
          } else if (state.marker) {
            // After compaction inside a turn, refresh only a documentarian's editorial context.
            const marker = state.marker
            state.marker = undefined
            if (state.editorial)
              parts.push(contextOf(await cairn("coordination", "TurnStart", id, { cwd: state.cwd, turn_id: state.turn,
                source: "compact", compaction_marker: marker, documentarian_refresh: "1" })))
          } else if (state.cue) {
            state.cue = false
            parts.push(contextOf(await cairn("coordination", "PostToolUse", id, { cwd: state.cwd, turn_id: state.turn })))
          }
        }
        if (commands.memory && (ready.length || state.compacted) && !await memoryDisabled(state.cwd)) {
          const prompt = ready.map(p => p.text).filter(Boolean).join("\n\n")
          if (prompt) state.lastPrompt = prompt
          const startup = !state.started || state.compacted
          const source = !startup ? undefined : state.compacted ? "compact" : await hasHistory(id) ? "resume" : "startup"
          state.started = true
          state.compacted = false
          parts.push(contextOf(await recall(id, state, startup
            ? { hook_event_name: "SessionStart", source, prompt: prompt || state.lastPrompt }
            : { hook_event_name: "UserPromptSubmit", prompt })))
        }
        const text = parts.filter(Boolean).join("\n\n")
        // Without a description the context stays out of the transcript, like hook context in other harnesses.
        if (text) event.messages.push({ text })
      },

      // The session would go idle. An inbox item returned here continues the execution.
      idle: async event => {
        const state = await known(event.sessionID)
        if (state && !closing) await ended(event.sessionID, state, true)
      },

      model: async event => {
        if (event.kind !== "primary" || !event.model) return
        if (await session(event.sessionID)) touch(models, event.sessionID, `${event.model.providerID}/${event.model.id}`)
      },

      compaction: async event => {
        const state = await session(event.sessionID)
        if (!state) return
        state.marker = randomUUID()
        if (commands.memory) {
          state.compacted = true
          const snapshot = dialogue(event.sessionID)
          await snapshot.catch(() => undefined)
          void capture(event.sessionID, state, "PreCompact", snapshot)
        }
      },

      tool: async event => {
        const state = await known(event.sessionID)
        if (!state || closing) return
        if (state.turn) state.cue = true
        if (!commands.memory) return
        if (event.status === "error") {
          const message = String(event.error?.message ?? event.error ?? "").slice(0, 4096)
          void enqueue(event.sessionID, async () => {
            if (!await memoryDisabled(state.cwd))
              await cairn("memory", "PostToolUseFailure", event.sessionID, { cwd: state.cwd, error: message })
          })
          return
        }
        const name = FILE_TOOLS[event.tool]
        const input = event.input ?? {}
        const path = input.path ?? input.filePath
        if (!name || typeof path !== "string" || !path) return
        if (event.tool === "read" && !["text", "media"].includes(event.result?.output?.type)) return
        const file = isAbsolute(path) ? path : resolve(state.cwd ?? directory, path)
        void enqueue(event.sessionID, async () => {
          if (!await memoryDisabled(state.cwd))
            await cairn("memory", "PostToolUse", event.sessionID, { cwd: state.cwd, tool_name: name, tool_input: { file_path: file } })
        })
      },

      event: async event => {
        const id = event?.data?.sessionID
        if (!id) return
        if (event.type === "session.deleted") {
          const state = await known(id)
          sessions.delete(id)
          prompts.delete(id)
          models.delete(id)
          children.delete(id)
          if (state?.registered) await cairn("coordination", "SessionEnd", id, { cwd: state.cwd, turn_id: state.turn })
          return
        }
        // The idle hook does not run after an interrupted or failed execution.
        const state = await known(id)
        if (state && !closing) await ended(id, state, false)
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
        const onEvent = guard("event", handlers.event)
        try {
          for (let next = await events.next(); !next.done; next = await events.next()) await onEvent(next.value)
        } catch (error) {
          if (!closing) warn("event stream ended", error)
        }
      })()
    })

    return async () => {
      closing = true
      try { await events?.return?.() } catch {}
      // A one-shot `opencode run` gives its server a few seconds to stop. Let turn ends that
      // have started finish (they queue captures), then leave and finish captures together.
      await Promise.race([Promise.allSettled([...ending]), delay(SHUTDOWN_WAIT_MS)])
      const followed = await Promise.all([...sessions].map(([id, state]) => state.then(value => [id, value], () => [id, undefined])))
      await Promise.all([...queues.values(), ...followed.filter(([, state]) => state?.registered)
        .map(([id, state]) => cairn("coordination", "SessionEnd", id, { cwd: state.cwd, turn_id: state.turn }))])
      sessions.clear()
      prompts.clear()
    }
  },
}
