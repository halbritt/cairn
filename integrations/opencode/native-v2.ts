import { define } from "@opencode/plugin/promise/plugin"
import { z } from "../node_modules/zod/index.js"
import * as adapter from "../tools/cairn"

export default define({
  id: "cairn.native-tools",
  async setup(api) {
    await api.tool.transform(registry => {
      for (const [exportName, tool] of Object.entries(adapter)) {
        const name = `cairn_${exportName}`
        // OpenCode V2 repairs arguments when the root type is the string "object".
        // The equivalent JSON Schema type array keeps the original caller input.
        const schema = { ...z.toJSONSchema(z.object(tool.args).strict(), { io: "input", unrepresentable: "any" }),
          type: ["object"] }
        registry.add({
          name,
          description: tool.description,
          options: { codemode: false },
          input: {
            "~standard": {
              version: 1,
              vendor: "cairn",
              // The adapter validates the original input before it can call the CLI.
              validate: value => ({ value }),
              jsonSchema: { input: () => schema, output: () => schema },
            },
          },
          async execute(args, context) {
            const text = await tool.execute(args, {
              sessionID: context.sessionID,
              abort: context.signal,
              async ask(request) {
                await api.permission.assert({
                  action: request.permission,
                  resources: request.patterns,
                  save: request.always,
                  metadata: request.metadata,
                  sessionID: context.sessionID,
                  agent: context.agent,
                  source: { type: "tool", messageID: context.messageID, id: context.id },
                })
              },
            })
            return { content: [{ type: "text", text }] }
          },
        })
      }
    })
  },
})
