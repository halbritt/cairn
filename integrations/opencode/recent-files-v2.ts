import { define } from "@opencode/plugin/promise/plugin"
import { createRecentFileHooks } from "../tools/cairn-recent-files"

export default define({
  id: "cairn.recent-files",
  async setup(api) {
    const hooks = createRecentFileHooks(api.location.directory)
    await api.tool.hook("execute.after", hooks["tool.execute.after"])
    await api.tool.hook("execute.before", hooks["tool.execute.before"])
  },
})
