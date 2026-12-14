// Session-local file observations shared by the V2 plugin and the hook contract tests.
import { isAbsolute, parse, relative, resolve, sep } from "node:path"

const maxFiles = 16
const maxSessions = 128
const lifetime = 15 * 60 * 1000

type ToolCompletion = {
  tool: string
  sessionID: string
  status: string
  input?: unknown
  result?: { output?: unknown }
}

function observedPaths(event: ToolCompletion): unknown[] {
  const input = event.input as { path?: unknown; filePath?: unknown } | undefined
  const output = event.result?.output
  switch (event.tool) {
    case "read": {
      const type = (output as { type?: unknown } | undefined)?.type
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

function containedFile(workspace: string, path: unknown) {
  if (typeof path !== "string" || !path || /[\p{Cc}\uD800-\uDFFF]/u.test(path)) return undefined
  const name = relative(workspace, resolve(workspace, path)).split(sep).join("/")
  if (!name || name === ".." || name.startsWith("../") || isAbsolute(name) ||
      name.trim() !== name || Buffer.byteLength(name, "utf8") > 512 || /[\\:\p{Cc}\uD800-\uDFFF]/u.test(name)) return undefined
  return name
}

export function createRecentFileHooks(worktree: string) {
  // Instance-local, session-separated, and never persisted. Expiration is checked
  // on hook activity; an idle instance retains only this bounded map until exit.
  const sessions = new Map<string, Map<string, number>>()
  const workspace = isAbsolute(worktree) ? resolve(worktree) : undefined
  function prune(now: number) {
    for (const [id, files] of sessions) {
      for (const [name, readAt] of files) if (now - readAt >= lifetime) files.delete(name)
      if (files.size === 0) sessions.delete(id)
    }
  }
  return {
    "tool.execute.after": async (event: ToolCompletion) => {
      // OpenCode may supply the filesystem root outside a workspace.
      if (event.status !== "completed" || !workspace || workspace === parse(workspace).root) return
      const id = event.sessionID
      if (!id || Buffer.byteLength(id) > 240) return
      const now = Date.now()
      prune(now)
      const names = new Set(observedPaths(event).map(path => containedFile(workspace, path)).filter(name => name !== undefined))
      if (!names.size) return
      const files = sessions.get(id) ?? new Map<string, number>()
      for (const name of names) {
        files.delete(name)
        files.set(name, now)
      }
      while (files.size > maxFiles) files.delete(files.keys().next().value!)
      sessions.delete(id)
      sessions.set(id, files)
      while (sessions.size > maxSessions) sessions.delete(sessions.keys().next().value!)
    },
    "tool.execute.before": async (event: { tool: string; sessionID: string; input: unknown }) => {
      if (event.tool !== "cairn_search") return
      prune(Date.now())
      const args = event.input as Record<string, unknown> | undefined
      // Explicit arguments, retained requests and later pages must not acquire
      // new intent as the agent reads more files. [] explicitly disables hints.
      if (!args || typeof args !== "object" || args.entities !== undefined || args.browse ||
          args.request_id !== undefined || (args.offset !== undefined && args.offset !== 0)) return
      const files = sessions.get(event.sessionID)
      if (files?.size) args.entities = [...files.keys()].map(name => ({ kind: "file", name }))
    },
  }
}
