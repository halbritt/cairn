import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

export default { id: "cairn-skill", async setup(ctx) {
  await ctx.skill.transform(event => {
    for (const name of ["cairn","cairn-coordinator"]) {
      const path = fileURLToPath(new URL("./skills/" + name + "/SKILL.md", import.meta.url))
      const text = readFileSync(path, "utf8")
      const [, front, body] = text.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n([\s\S]*)$/)
      const description = front.match(/^description:[ \t]+(.+)$/m)[1].trim()
      event.add({ id: name, name, path, content: body.trim(),
        description: description.startsWith('"') ? JSON.parse(description) : description })
    }
  })
} }
