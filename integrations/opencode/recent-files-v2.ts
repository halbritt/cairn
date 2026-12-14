import { define } from "@opencode/plugin/promise/plugin"
import { resolve } from "node:path"
import { createRecentFileHooks } from "../tools/cairn-recent-files"

export default define({
  id: "cairn.recent-files",
  async setup(api) {
    const worktree = api.location.directory
    const hooks = createRecentFileHooks(worktree)
    await api.tool.hook("execute.after", async event => {
      if (event.status !== "completed") return
      const args = event.input as Record<string, unknown> | undefined
      if (event.tool !== "read") {
        await hooks["tool.execute.after"]({ ...event, args })
        return
      }
      const path = args?.path
      const output = event.result.output as { type?: unknown } | undefined
      if (typeof path !== "string" || !output || !["text", "media"].includes(String(output.type))) return
      await hooks["tool.execute.after"](event, {
        metadata: { display: { type: "file", path: resolve(worktree, path) } },
      })
    })
    await api.tool.hook("execute.before", async event => {
      const call = { args: event.input }
      await hooks["tool.execute.before"](event, call)
      event.input = call.args
    })
  },
})
