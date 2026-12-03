// Run the adapter installed by this CLI against a disposable Unix-socket API.
import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { randomUUID } from "node:crypto"
import { access, mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises"
import { createServer } from "node:http"
import { homedir, tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { pathToFileURL } from "node:url"

const binary = resolve(process.argv[2])
const modules = process.argv[3] ?? join(process.env.XDG_CONFIG_HOME ?? join(homedir(), ".config"), "opencode/node_modules")
await access(join(modules, "@opencode-ai/plugin/package.json"))
const root = await mkdtemp(join(tmpdir(), "cairn-opencode-writes-"))
const socket = join(root, "api.sock"), tokenFile = join(root, "profile.token")
const repo = "/fixture/source", token = randomUUID(), holder = "agent/" + randomUUID()
const target = { record_id: randomUUID(), version: 4 }, proposal = { record_id: randomUUID(), version: 1 }
const soloRecord = { record_id: randomUUID(), version: 1 }
const pending = { campaign: "build", disposition: "pending", proposal, holder, binding_revision: 2, editor_online: true }
const calls = []
const server = createServer(async (req, res) => {
  let body = ""
  for await (const chunk of req) body += chunk
  const operation = req.url.slice("/v1/".length)
  const writer = req.headers["cairn-writer"] ? JSON.parse(Buffer.from(req.headers["cairn-writer"], "base64url")) : {}
  calls.push({ operation, writer, auth: req.headers.authorization, body: JSON.parse(body) })
  const created = operation === "create", rejected = writer.native_session_id === "ses_refused"
  const retry = calls.filter(c => c.writer.native_session_id === writer.native_session_id && c.body.request_id === calls.at(-1).body.request_id).length > 1
  const disposition = retry ? { campaign: "build", disposition: "accepted", proposal, editor_online: false } : pending
  const routed = created ? disposition : { ...disposition, target }
  res.writeHead(rejected ? 403 : 200, { "content-type": "application/json" })
  res.end(JSON.stringify(rejected
    ? { schema: "cairn.response/1", ok: false, status: "AUTHORITY_DENIED", message: "writer rejected" }
    : { schema: "cairn.response/1", ok: true, data: {
      ...(created ? (writer.native_session_id === "ses_worker" ? proposal : soloRecord) : target), body: "private source body",
      ...(writer.native_session_id === "ses_worker" ? { documentarian: routed } : {}),
    } }))
})
try {
  await writeFile(tokenFile, token, { mode: 0o600 })
  await new Promise((done, fail) => server.once("error", fail).listen(socket, done))
  for (const messaging of [false, true]) {
    const dir = join(root, messaging ? "messaging" : "ordinary")
    await mkdir(dir)
    execFileSync(binary, ["opencode-install", "--config-dir", dir, "--token-file", tokenFile, "--socket", socket,
      "--repo", repo, "--task", "declared-task", "--run", "declared-run", ...(messaging ? ["--messaging"] : [])])
    await symlink(resolve(modules), join(dir, "node_modules"), "dir")
    const tools = await import(pathToFileURL(join(dir, "tools/cairn.ts")))
    assert.equal("send" in tools, messaging)
    const draft = { body: "changed", kind: "note", claim_type: "self", scope: { repo, task_id: "*", run_id: "*" } }
    const invoke = async (tool, args, sessionID, allow = true) => {
      const permissions = []
      try {
        return JSON.parse(await tools[tool].execute(args, {
          sessionID, abort: new AbortController().signal,
          ask: async req => { permissions.push(req); if (!allow) throw Error("user denied") },
        }))
      } finally {
        assert.deepEqual(permissions, [{ permission: "cairn_" + tool, patterns: [repo], always: [repo], metadata: {} }])
      }
    }
    for (const [operation, tool, payload] of [
      ["create", "remember", { body: "guidance" }],
      ["revise", "edit", { body: "guidance" }],
      ["append", "edit", { append: "more" }],
      ["replace", "edit", { replace: { old_text: "guidance", new_text: "corrected" } }],
      ["set-sections", "edit", { set_sections: { Evidence: "observed" } }],
      ["cite", "edit", { evidence_citations: [] }],
      ["edit", "edit", { draft }],
    ]) {
      const args = { request_id: randomUUID(), ...(tool === "edit" ? { record_id: target.record_id, expected_version: target.version } : {}), ...payload }
      for (const session of ["ses_worker", "ses_solo"]) {
        const count = calls.length
        const result = await invoke(tool, args, session)
        assert.equal(calls.length, count + 1)
        const call = calls.at(-1)
        assert.equal(call.operation, operation)
        assert.deepEqual(call.writer, { native_session_id: session })
        assert.equal(call.auth, "Bearer " + token)
        assert.equal(call.body.request_id, args.request_id)
        assert.equal("writer" in call.body, false)
        const ref = tool === "edit" ? target : (session === "ses_worker" ? proposal : soloRecord)
        assert.deepEqual(result, { ...ref, request_id: args.request_id, ...(session === "ses_worker" ? {
          documentarian: tool === "edit" ? { ...pending, target } : pending,
        } : {}) })
      }
      const retried = await invoke(tool, args, "ses_worker")
      assert.deepEqual(retried.documentarian, { campaign: "build", disposition: "accepted", proposal,
        ...(tool === "edit" ? { target } : {}), editor_online: false })
    }
    const args = { request_id: randomUUID(), body: "guidance" }
    const count = calls.length
    await assert.rejects(invoke("remember", args, "ses_worker", false), /user denied/)
    await assert.rejects(invoke("remember", args, ""), /valid native OpenCode session ID/)
    assert.equal(calls.length, count)
    await assert.rejects(invoke("remember", args, "ses_refused"), /writer rejected/)
    assert.equal(calls.length, count + 1, "denied writes must not retry without their writer")
  }
  console.log("OpenCode ordinary and messaging adapters preserved writer identity and proposal receipts for all seven write modes")
} finally {
  await new Promise(done => server.close(done))
  await rm(root, { recursive: true, force: true })
}
