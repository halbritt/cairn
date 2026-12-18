// Installed as tools/cairn.ts alongside the Cairn connection settings.
import { execFile } from "node:child_process"
import { createHash, randomUUID } from "node:crypto"
import { lstat, mkdir, open, readFile, rename, unlink } from "node:fs/promises"
import { homedir } from "node:os"
import { isAbsolute, join } from "node:path"
import { z, type ZodRawShape } from "../node_modules/zod/index.js"

type ToolContext = {
  sessionID: string
  abort: AbortSignal
  ask(request: { permission: string; patterns: string[]; always: string[]; metadata: Record<string, unknown> }): Promise<void>
}
const toolProfile = process.env.CAIRN_OPENCODE_TOOL_PROFILE ?? "compact/1"
if (toolProfile !== "full" && toolProfile !== "compact/1") {
  throw new Error("CAIRN_OPENCODE_TOOL_PROFILE must be full or compact/1")
}
const profiledDescription = (full: string, compact: string) =>
  toolProfile === "compact/1" ? compact : full

function validatedTool<Args extends ZodRawShape>(definition: {
  args: Args
  description: string
  execute(args: z.output<z.ZodObject<Args>>, context: ToolContext): Promise<string>
}) {
  const schema = z.object(definition.args).strict()
  return { ...definition, async execute(args: unknown, context: ToolContext) {
    const parsed = schema.safeParse(args)
    if (!parsed.success) throw new Error("INVALID_REQUEST: invalid arguments for Cairn tool")
    return definition.execute(parsed.data, context)
  } }
}

const contextFields = {
  revision: z.string().optional(), workspace_sha256: z.string().optional(),
  task_class: z.string().optional(), task_phase: z.string().optional(),
  binding_id: z.string().optional(), capability_id: z.string().optional(),
}

const entities = z.array(z.object({ kind: z.enum(["file", "symbol"]), name: z.string().min(1) }).strict()).max(16).optional().describe(profiledDescription("Explicit file or symbol associations. File names are canonical repository-relative paths; symbols are qualified labels. Names are case-sensitive; no alias or rename resolution. Fallible relevance metadata, never authority or observed workspace state.", "Optional exact repository-relative file or qualified symbol hints; fallible relevance metadata, not authority or observed workspace state."))

const absolutePath = z.string().refine(isAbsolute, "Use an absolute installation path")
const declaredScope = z.string().refine(value => value.trim() !== "" && value !== "*" &&
  Buffer.byteLength(value, "utf8") <= 256 && !/[\u0000\uD800-\uDFFF]/u.test(value),
  "Use 1-256 UTF-8 bytes, without NUL or wildcard")
const settingsSchema = z.object({
  executable: absolutePath,
  socket: absolutePath,
  token_file: absolutePath,
  repo: z.string().min(1).refine(value => value !== "*"),
  tokens: z.number().int().min(256).max(1000000).default(16000),
  max_tokens: z.number().int().min(256).max(1000000).default(160000),
  output_max_bytes: z.number().int().min(0).max(1000000).default(12000),
  task_id: declaredScope.optional(),
  run_id: declaredScope.optional(),
  messaging: z.boolean().optional(),
  context: z.object({
    revision: z.string().optional(),
    workspace_sha256: z.string().optional(),
    task_class: z.string().optional(),
    task_phase: z.string().optional(),
    binding: z.string().optional(),
    capability: z.string().optional(),
  }).strict().optional(),
}).strict().refine(config => config.run_id === undefined || config.task_id !== undefined,
  "A declared run_id requires task_id").refine(config => config.max_tokens >= config.tokens,
  "max_tokens must cover the default tokens room")
type Settings = ReturnType<typeof settingsSchema.parse>

async function settings(name: string, context: ToolContext) {
  const config = settingsSchema.parse(JSON.parse(await readFile(new URL("../cairn.json", import.meta.url), "utf8")))
  await context.ask({ permission: "cairn_" + name, patterns: [config.repo], always: [config.repo], metadata: {} })
  return config
}

function nativeSessionID(context: ToolContext) {
  const session = context.sessionID
  if (!session || session === "*" || Buffer.byteLength(session) > 240 || /[\s\p{Cc}]/u.test(session)) {
    throw new Error("Cairn requires a valid native OpenCode session ID")
  }
  return session
}

function searchScope(config: Settings, context: ToolContext) {
  const session = nativeSessionID(context)
  return { repo: config.repo, task_id: config.task_id ?? "opencode/" + session, run_id: config.run_id ?? session }
}

const diagnosticLineRegex = /(error|panic|fatal|fail|exception|traceback|assert|exit code|signal|refused|stack)/i

function isTruthyEnv(value: string | undefined): boolean {
  if (!value) return false
  const normalized = value.trim().toLowerCase()
  return normalized === "1" || normalized === "true" || normalized === "yes"
}

function effectiveOutputMaxBytes(config: Settings): number {
  if (isTruthyEnv(process.env.CAIRN_UNBOUNDED_TOOL_OUTPUT)) return 0
  for (const name of ["CAIRN_OPENCODE_OUTPUT_MAX_BYTES", "CAIRN_TOOL_OUTPUT_MAX_BYTES"]) {
    const raw = process.env[name]?.trim()
    if (raw && /^\d+$/.test(raw)) {
      const parsed = Number(raw)
      if (Number.isSafeInteger(parsed) && parsed >= 0 && parsed <= 1000000) return parsed
    }
  }
  return config.output_max_bytes
}

function resolveSpoolDir(): string {
  const override = process.env.CAIRN_TOOL_OUTPUT_DIR?.trim()
  if (override && isAbsolute(override)) return override
  const xdg = process.env.XDG_STATE_HOME?.trim()
  if (xdg && isAbsolute(xdg)) return join(xdg, "cairn", "tool-output")
  return join(homedir(), ".local", "share", "cairn", "tool-output")
}

async function spoolRawOutput(raw: string, ext = "log"): Promise<string> {
  const dir = resolveSpoolDir()
  await mkdir(dir, { recursive: true, mode: 0o700 })
  const info = await lstat(dir)
  if (!info.isDirectory() || info.isSymbolicLink()) {
    throw new Error("spool directory must be a real directory")
  }
  const stamp = new Date().toISOString().replace(/[-:]/g, "").replace(/\.\d+Z$/, "Z")
  const safeExt = ext.replace(/[^a-zA-Z0-9]/g, "") || "log"
  const finalPath = join(dir, `${stamp}-${randomUUID()}.${safeExt}`)
  const tmpPath = join(dir, `.spool-${randomUUID()}`)
  const handle = await open(tmpPath, "wx", 0o600)
  try {
    await handle.writeFile(raw, "utf8")
  } finally {
    await handle.close()
  }
  try {
    await rename(tmpPath, finalPath)
  } catch (err) {
    await unlink(tmpPath).catch(() => {})
    throw err
  }
  return finalPath
}

function slicePrefixUTF8(text: string, maxBytes: number): { prefix: string, endBytes: number } {
  const raw = Buffer.from(text, "utf8")
  if (maxBytes <= 0 || raw.length === 0) return { prefix: "", endBytes: 0 }
  if (raw.length <= maxBytes) return { prefix: text, endBytes: raw.length }
  let cut = maxBytes
  while (cut > 0 && (raw[cut]! & 0xc0) === 0x80) cut--
  if (cut === 0) return { prefix: "", endBytes: 0 }
  const half = Math.floor(cut / 2)
  const searchStart = Math.max(half, cut - 256)
  for (let i = cut - 1; i >= searchStart; i--) {
    if (raw[i] === 0x0a) {
      const cand = i > 0 && raw[i - 1] === 0x0d ? i - 1 : i
      if (cand > 0) { cut = cand; break }
    }
  }
  return { prefix: raw.subarray(0, cut).toString("utf8"), endBytes: cut }
}

function sliceSuffixUTF8(text: string, maxBytes: number): { suffix: string, startBytes: number } {
  const raw = Buffer.from(text, "utf8")
  const total = raw.length
  if (maxBytes <= 0 || total === 0) return { suffix: "", startBytes: total }
  if (total <= maxBytes) return { suffix: text, startBytes: 0 }
  let start = total - maxBytes
  while (start < total && (raw[start]! & 0xc0) === 0x80) start++
  if (start >= total) return { suffix: "", startBytes: total }
  const windowEnd = Math.min(total, start + Math.min(256, Math.floor((total - start) / 2)))
  for (let i = start; i < windowEnd; i++) {
    if (raw[i] === 0x0a && i + 1 < total) {
      start = i + 1
      break
    }
  }
  return { suffix: raw.subarray(start).toString("utf8"), startBytes: start }
}

function extractDiagnosticLines(middle: string, maxBytes: number): { lines: string[], bytes: number } {
  if (maxBytes <= 0 || middle === "") return { lines: [], bytes: 0 }
  const seen = new Set<string>()
  const lines: string[] = []
  let used = 0
  for (const rawLine of middle.split("\n")) {
    const clean = rawLine.replace(/\r$/, "")
    const trimmed = clean.trim()
    if (!trimmed || !diagnosticLineRegex.test(trimmed) || seen.has(trimmed)) continue
    seen.add(trimmed)
    const sep = lines.length > 0 ? 1 : 0
    const remaining = maxBytes - used - sep
    if (remaining <= 0) break
    const bounded = Buffer.byteLength(clean, "utf8") > remaining
      ? slicePrefixUTF8(clean, remaining).prefix : clean
    if (!bounded) break
    lines.push(bounded)
    used += sep + Buffer.byteLength(bounded, "utf8")
  }
  return { lines, bytes: used }
}

function buildExcerptText(raw: string, maxBytes: number, fullPath: string): { excerpt: string, omittedBytes: number } {
  const total = Buffer.byteLength(raw, "utf8")
  if (maxBytes <= 0 || total <= maxBytes) return { excerpt: raw, omittedBytes: 0 }
  const rawBuf = Buffer.from(raw, "utf8")
  const footerTemplate = `\n[... omitted ${total} of ${total} bytes; full output: ${fullPath} ...]\n`
  const diagHeader = "\n[... diagnostic lines from omitted middle ...]\n"
  const markerReserve = Buffer.byteLength(footerTemplate, "utf8") + Buffer.byteLength(diagHeader, "utf8")
  if (maxBytes <= markerReserve + 32) {
    const compactFooter = `\n[... full output (${total} bytes): ${fullPath} ...]`
    const footerBytes = Buffer.byteLength(compactFooter, "utf8")
    if (footerBytes >= maxBytes) {
      const trimmed = slicePrefixUTF8(compactFooter, maxBytes)
      return { excerpt: trimmed.prefix, omittedBytes: Math.max(1, total - trimmed.endBytes) }
    }
    const head = slicePrefixUTF8(raw, maxBytes - footerBytes)
    return { excerpt: head.prefix + compactFooter, omittedBytes: Math.max(1, total - head.endBytes) }
  }
  const contentBudget = maxBytes - markerReserve
  const headBudget = Math.floor(contentBudget * 35 / 100)
  const diagBudget = Math.floor(contentBudget * 30 / 100)
  const tailBudget = contentBudget - headBudget - diagBudget
  let head = slicePrefixUTF8(raw, headBudget)
  let tail = sliceSuffixUTF8(rawBuf.subarray(head.endBytes).toString("utf8"), tailBudget)
  let middle = rawBuf.subarray(head.endBytes, head.endBytes + tail.startBytes).toString("utf8")
  let diag = extractDiagnosticLines(middle, diagBudget)
  if (diag.lines.length === 0 && diagBudget > 0) {
    const extraHead = Math.floor(diagBudget / 2)
    head = slicePrefixUTF8(raw, headBudget + extraHead)
    tail = sliceSuffixUTF8(rawBuf.subarray(head.endBytes).toString("utf8"), tailBudget + (diagBudget - extraHead))
    middle = rawBuf.subarray(head.endBytes, head.endBytes + tail.startBytes).toString("utf8")
    diag = extractDiagnosticLines(middle, Math.floor(diagBudget / 4))
  }
  const included = head.endBytes + diag.bytes + Buffer.byteLength(tail.suffix, "utf8")
  const omittedBytes = Math.max(1, total - included)
  const footer = `\n[... omitted ${omittedBytes} of ${total} bytes; full output: ${fullPath} ...]\n`
  const assembled = head.prefix + (diag.lines.length > 0 ? diagHeader + diag.lines.join("\n") : "") + footer + tail.suffix
  if (Buffer.byteLength(assembled, "utf8") > maxBytes) {
    return { excerpt: slicePrefixUTF8(assembled, maxBytes).prefix, omittedBytes }
  }
  return { excerpt: assembled, omittedBytes }
}

type SessionRef = { agent_id: string, execution_id: string }

function call(config: Settings, context: ToolContext, args: string[], input?: unknown, session?: SessionRef | "writer"): Promise<unknown> {
  const identity = session === "writer" ? ["--writer-session", nativeSessionID(context)]
    : session ? ["--agent-id", session.agent_id, "--execution-id", session.execution_id] : []
  const command = ["agent", ...identity,
    "--socket", config.socket, "--token-file", config.token_file, ...args]
  // Process arguments replace lone UTF-16 surrogates before Cairn can inspect them.
  if ([config.executable, ...command].some(value => /[\uD800-\uDFFF]/u.test(value))) {
    return Promise.reject(new Error("INVALID_REQUEST: CLI arguments require well-formed Unicode"))
  }
  const outMax = effectiveOutputMaxBytes(config)
  return new Promise((resolve, reject) => {
    const child = execFile(config.executable, command,
      { encoding: "utf8", timeout: 30000, maxBuffer: 4 * 1024 * 1024, signal: context.abort }, async (error, stdout, stderr) => {
        let response: { schema?: unknown, ok?: unknown, message?: unknown, data?: unknown } | undefined
        try { response = JSON.parse(stdout) } catch { response = undefined }
        if (response !== undefined) {
          if (!error && response.schema === "cairn.response/1" && response.ok === true) {
            resolve(response.data)
            return
          }
          const base = typeof response.message === "string" && response.message.trim() !== ""
            ? response.message : "Cairn CLI request failed"
          const extraErr = typeof stderr === "string" ? stderr.trim() : ""
          let combined = extraErr && !base.includes(extraErr) ? `${base}; stderr: ${extraErr}` : base
          if (outMax > 0 && Buffer.byteLength(combined, "utf8") > outMax) {
            try {
              const fullPath = await spoolRawOutput(combined, "log")
              const bounded = buildExcerptText(combined, outMax, fullPath)
              combined = bounded.excerpt
            } catch {
              combined = slicePrefixUTF8(combined, outMax).prefix
            }
          }
          reject(new Error(combined))
          return
        }
        const errCode = typeof (error as { code?: unknown } | null)?.code === "number" ? (error as { code: number }).code : undefined
        const errSignal = error?.signal ?? undefined
        const meta: string[] = []
        if (errCode !== undefined) meta.push(`exit_code=${errCode}`)
        if (errSignal) meta.push(`signal=${errSignal}`)
        const diag = [typeof stderr === "string" ? stderr.trim() : "", typeof stdout === "string" ? stdout.trim() : ""]
          .filter(Boolean).join("\n") || error?.message || "no response output"
        let detail = diag
        if (outMax > 0 && Buffer.byteLength(diag, "utf8") > outMax) {
          try {
            const fullPath = await spoolRawOutput(diag, "log")
            detail = buildExcerptText(diag, outMax, fullPath).excerpt
          } catch {
            detail = slicePrefixUTF8(diag, outMax).prefix
          }
        }
        const label = meta.length > 0 ? `Cairn CLI failed (${meta.join(", ")})` : "Cairn CLI failed without a valid response"
        reject(new Error(`${label}: ${detail}`))
      })
    child.stdin?.on("error", () => reject(new Error("Cairn CLI input pipe failed")))
    child.stdin?.end(input === undefined ? undefined : JSON.stringify(input))
  })
}

async function renderBounded(value: unknown, config: Settings, room?: number): Promise<string> {
  const outMax = effectiveOutputMaxBytes(config)
  const compact = JSON.stringify(value)
  if (outMax === 0) return compact
  const limit = room !== undefined ? Math.min(room, outMax) : outMax
  if (Buffer.byteLength(compact, "utf8") <= limit) return compact
  const pretty = JSON.stringify(value, null, 2)
  const total_bytes = Buffer.byteLength(pretty, "utf8")
  const full_output_path = await spoolRawOutput(pretty, "json")
  for (let cap = Math.max(128, limit - 256); cap >= 64; cap = Math.floor(cap * 3 / 4)) {
    const { excerpt, omittedBytes } = buildExcerptText(pretty, cap, full_output_path)
    const encoded = JSON.stringify({ truncated: true, total_bytes, omitted_bytes: omittedBytes, full_output_path, excerpt })
    if (Buffer.byteLength(encoded, "utf8") <= limit) return encoded
    if (cap === 64) break
  }
  return JSON.stringify({ truncated: true, total_bytes, omitted_bytes: total_bytes, full_output_path })
}

function render(value: unknown, config: Settings, room = config.tokens) {
  const text = JSON.stringify(value)
  if (Buffer.byteLength(text, "utf8") > room) {
    throw new Error("BUDGET_REFUSED: tool result exceeds memory input room")
  }
  return text
}

function readAllowance(config: Settings, available?: number, memory?: number) {
  const room = available ?? config.tokens
  if (room > config.max_tokens) throw new Error("INVALID_REQUEST: available_tokens exceeds configured ceiling " + config.max_tokens)
  const allowance = memory ?? room
  if (allowance > room) throw new Error("INVALID_REQUEST: memory_budget_bytes exceeds available_tokens " + room)
  return { room, allowance }
}

const pullArgs = {
  request_id: z.string().uuid(),
  receipt_id: z.string().uuid(),
  handle: z.string().uuid(),
}
const searchView = z.object({
  schema: z.literal("cairn.agent-search/1"),
  index: z.array(z.object({ pull_arguments: z.object(pullArgs), pull_command: z.string().optional() }).passthrough()),
}).passthrough()
const revisionRef = z.object({ record_id: z.string().uuid(), version: z.number().int().positive() })
const writeResult = revisionRef.extend({
  documentarian: z.object({
    campaign: z.string().min(1), disposition: z.string().min(1), proposal: revisionRef,
    target: revisionRef.optional(), holder: z.string().optional(),
    binding_revision: z.number().int().positive().optional(), editor_online: z.boolean(),
  }).optional(),
})

async function writeMemory(config: Settings, context: ToolContext, operation: string, request: { request_id: string } & Record<string, unknown>) {
  const result = await call(config, context, [operation], request, "writer")
  return render({ ...writeResult.parse(result), request_id: request.request_id }, config)
}

const preparationGuidance = "No note saved. These are possible predecessors, not verified replacements. Pull complete current bodies with pull_arguments and compare subject, scope, pins and evidence. Same active A note: use cairn_edit with its expected_version and a new request_id, preserving unrelated content. Distinct knowledge: use cairn_remember. Separate obsolete record: formal supersession requires protected preview and authorized local/operator access; do not borrow another profile. B/C changes need their authority path. Empty or budget-limited results do not prove no predecessor exists. Search failure is not clearance to save."

// Native OpenCode returns plain JSON. Measure the added field with the same
// encoder, including its separating comma and any escaped guidance bytes.
const preparation = { note_saved: false, guidance: preparationGuidance }
const preparationOverhead = Buffer.byteLength(JSON.stringify({ preparation }), "utf8") - 1

const searchFields = {
  inspection_policy: z.enum(["first-fitting-whole/1", "first-fitting-whole/2"]).optional().describe(profiledDescription("Use /2 for expansion within declared memory room; /1 retains the 24000-byte ceiling. Both reserve the actual charged whole-pull cost of the first ranked eligible group that fits. Requires memory_budget_bytes and excludes min_pull_bytes. The first index group is the reserved target; larger skipped groups may be more relevant. Inspect memory_budget.inspection_status/skipped_units. Pull remains explicit and revalidates current access; no body is automatically delivered. Repeat on retries/pages; changed intent needs a new request UUID.", "first-fitting-whole/1 or /2; needs memory_budget_bytes, no min_pull_bytes.")),
  min_pull_bytes: z.number().int().min(1).max(24000).optional().describe(profiledDescription("Optional minimum charged expansion allowance reserved within memory_budget_bytes; cannot exceed that cap. Reduces search presentation room, not required context or policy input room. Not plain body bytes or guaranteed source fit. Repeat on retries/pages; changing it needs a new request UUID. The reserve is granted once, not replenished by retries.", "Pull reserve in memory_budget_bytes, 1..min(24000, budget).")),
  memory_budget_bytes: z.number().int().min(256).max(1000000).optional().describe(profiledDescription("Optional smaller allowance for this search response and its receipt expansions, in UTF-8 bytes: 256 through available_tokens (or the configured default). Omit to preserve the existing budget. Repeat on retries/pages; changing this value requires a new request UUID. Does not enforce aggregate conversation usage.", "Smaller search+receipt byte allowance within available_tokens; repeat on retries.")),
  available_tokens: z.number().int().min(256).max(1000000).optional().describe(profiledDescription("Actual free input-context room for this search, in conservative UTF-8 bytes; not model capacity. Cannot exceed the configured host ceiling. Use memory_budget_bytes for a smaller memory allowance. Omit for the host default. Repeat on retries and pages; changed room needs a new request UUID. Does not measure or enforce whole-conversation context usage.", "Free input room in UTF-8 bytes (256..host ceiling); not model capacity.")),
  advisory_conflicts: z.boolean().optional().describe(profiledDescription("Opt in to qualified competing advisory positions. All must be eligible together; otherwise the group is omitted. Pulling a marked position returns its complete competing positions under the shared budget. Repeat on retries and later pages. Does not resolve disagreement or change authority.", "Include competing advisory groups; pull marked groups whole.")),
  entities: entities.describe(profiledDescription("Optional explicit file/symbol hints. With the recent-files plugin, omission on a fresh first search uses recent successful file reads; [] disables that behavior. Copy returned query_entities on retries and later pages. Names are fallible relevance metadata, not authority.", "Up to 16 exact file/symbol hints; [] disables recent-files plugin.")),
  context: z.object(contextFields).strict().optional().describe(profiledDescription("Context declared for this search only. May fill fields the host left unset; conflicting configured values are refused. Observe actual task state first. Does not certify execution or change repository/session scope. Repeat the same context on later pages.", "Declared search pins; host conflicts refuse. Not attestation.")),
  error_signature_sha256: z.string().regex(/^[a-fA-F0-9]{64}$/).optional().describe(profiledDescription("SHA-256 of a known failure signature. Prefers an eligible exact lesson version linked by a shareable operator review. May replace query text; cannot browse. Not proof of failure or correctness.", "Reviewed failure signature SHA-256 hint.")),
  kinds: z.array(z.enum(["note", "observation", "claim", "lesson", "procedure", "decision", "preference", "instruction"])).max(8).optional().describe(profiledDescription("Select any listed optional record label; empty means all. Required instructions always apply. Labels do not establish authority.", "Optional kind filter; required instructions still apply.")),
  query: z.string().optional().describe(profiledDescription("Words describing the memory needed. ASCII double quotes prefer exact case-sensitive text in a note; other lexical matches remain available.", "Query text; ASCII quotes prefer exact substring.")),
  semantic: z.boolean().optional().describe(profiledDescription("Optional semantic discovery for vocabulary mismatch; no browsing. Similarity is not confidence. Unavailable backends return labelled lexical fallback.", "Semantic discovery for vocabulary gaps; needs query.")),
  browse: z.boolean().optional(),
  offset: z.number().int().min(0).max(100000).optional().describe(profiledDescription("Set 0 to start ranked pagination, then pass page.next_offset with the same query, semantic mode, kinds and scope. Browsing uses browse.next_offset. Pages read current state and each has its own budget.", "Page offset; repeat query, filters, context, semantic mode.")),
  request_id: z.string().uuid().optional(),
}
const searchArgumentSchema = z.object(searchFields)
type SearchArguments = ReturnType<typeof searchArgumentSchema.parse>

// Shared ordinary retrieval; preparation adds bounded guidance, never a write.
async function executeSearch(args: SearchArguments, context: ToolContext, prepare: boolean) {
  const query = args.query ?? ""
  if (args.semantic && args.browse) throw new Error("INVALID_REQUEST: semantic discovery cannot be combined with browsing")
  if ((args.browse && (query !== "" || args.error_signature_sha256 || args.entities?.length)) || (!args.browse && query.trim() === "" && !args.error_signature_sha256 && !args.entities?.length)) {
    throw new Error("INVALID_REQUEST: search requires a query, entities, error_signature_sha256, or browse=true without search hints")
  }
  const config = await settings(prepare ? "prepare_note" : "search", context)
  const { room, allowance } = readAllowance(config, args.available_tokens, args.memory_budget_bytes)
  const receiptAllowance = allowance - (prepare ? preparationOverhead : 0)
  if (prepare && receiptAllowance < 256) throw new Error("BUDGET_REFUSED: note preparation needs room for guidance and a search receipt")
  let reserve = args.min_pull_bytes ?? 0
  if (args.inspection_policy !== undefined && (args.memory_budget_bytes === undefined || args.min_pull_bytes !== undefined)) {
    throw new Error("INVALID_REQUEST: inspection_policy requires memory_budget_bytes and excludes min_pull_bytes")
  }
  if (args.min_pull_bytes !== undefined && (args.memory_budget_bytes === undefined || reserve > Math.min(24000, receiptAllowance))) {
    throw new Error("INVALID_REQUEST: min_pull_bytes requires memory_budget_bytes and cannot exceed its receipt allowance (after preparation guidance)")
  }
  const scope = searchScope(config, context)
  const command = ["search", "--repo", scope.repo, "--task", scope.task_id, "--run", scope.run_id, "--tokens", String(room)]
  if (args.memory_budget_bytes !== undefined || prepare) command.push("--memory-budget-bytes", String(receiptAllowance))
  if (args.min_pull_bytes !== undefined) command.push("--min-pull-bytes", String(reserve))
  if (args.inspection_policy !== undefined) command.push("--inspection-policy", args.inspection_policy)
  if (args.request_id) command.push("--request-id", args.request_id)
  const declared: Record<string, string | undefined> = { ...args.context }
  for (const [key, value] of Object.entries(config.context ?? {})) {
    if (!value) continue
    const field = key === "binding" ? "binding_id" : key === "capability" ? "capability_id" : key
    if (declared[field] && declared[field] !== value) {
      throw new Error("INVALID_REQUEST: context." + field + " conflicts with configured context")
    }
    declared[field] = value
  }
  for (const [key, value] of Object.entries(declared)) {
    const flag = key === "binding_id" ? "binding" : key === "capability_id" ? "capability" : key.replaceAll("_", "-")
    if (value !== undefined) command.push("--" + flag, value)
  }
  for (const entity of args.entities ?? []) command.push("--entity-" + entity.kind, entity.name)
  for (const kind of args.kinds ?? []) command.push("--kind", kind)
  if (args.error_signature_sha256) command.push("--error-signature-sha256", args.error_signature_sha256)
  if (args.advisory_conflicts) command.push("--advisory-conflicts")
  if (args.semantic) command.push("--semantic")
  if (args.browse) command.push("--browse", "--offset", String(args.offset ?? 0))
  else {
    if (args.offset !== undefined) command.push("--offset", String(args.offset))
    command.push("--", query)
  }
  const view = searchView.parse(await call(config, context, command))
  if (args.inspection_policy !== undefined) {
    const parsed = z.object({
      schema: z.enum(["cairn.memory-budget/3", "cairn.memory-budget/4"]), bytes: z.number().int(),
      inspection_policy: z.enum(["first-fitting-whole/1", "first-fitting-whole/2"]),
      inspection_status: z.enum(["ready", "no_whole_fits", "no_candidates"]),
      min_pull_bytes: z.number().int().min(0).max(1000000).optional(),
      skipped_units: z.number().int().min(0).optional(),
    }).safeParse(view.memory_budget)
    if (!parsed.success || parsed.data.bytes !== receiptAllowance || parsed.data.inspection_policy !== args.inspection_policy) {
      throw new Error("INTEGRITY_FAILURE: inspection response did not preserve the requested policy and allowance")
    }
    reserve = parsed.data.min_pull_bytes ?? 0
    const expansionLimit = parsed.data.schema === "cairn.memory-budget/4" ? receiptAllowance : Math.min(24000, receiptAllowance)
    if (((parsed.data.schema === "cairn.memory-budget/4") !== (args.inspection_policy === "first-fitting-whole/2")) || reserve > expansionLimit || (parsed.data.inspection_status === "ready"
        ? reserve === 0 || view.index.length === 0
        : reserve !== 0 || view.index.length !== 0)) {
      throw new Error("INTEGRITY_FAILURE: inspection response has inconsistent target or reserve")
    }
    const remaining = view.bytes_remaining
    if (typeof remaining !== "number" || !Number.isSafeInteger(remaining) || remaining < 0 ||
        remaining > expansionLimit) {
      throw new Error("INTEGRITY_FAILURE: inspection response has invalid remaining allowance")
    }
    // A retry can return a spent balance. The sealed derived minimum stays in
    // the response; native presentation must coexist with the actual balance.
    reserve = remaining
  }
  // Native callers need the structured arguments, not a shell invocation.
  const index = view.index.map(({ pull_command, ...entry }) => entry)
  // Presentation metadata for repeatable retries/pages, not part of the seal.
  const result = render({ ...view, schema: "cairn.opencode-search/1", query_entities: args.entities ?? [], index,
    ...(prepare ? { preparation } : {}),
  }, config, allowance - reserve)
  if (args.memory_budget_bytes !== undefined || prepare) {
    const remaining = view.bytes_remaining
    if (typeof remaining !== "number" || !Number.isSafeInteger(remaining) || remaining < 0 ||
        Buffer.byteLength(result, "utf8") + remaining > allowance) {
      throw new Error("BUDGET_REFUSED: native search presentation and receipt allowance exceed memory budget")
    }
  }
  return result
}

export const search = validatedTool({
  description: profiledDescription("Search repository memory in the host's configured task/run scope, defaulting to this OpenCode session, with a query or browse=true without a query. Browsing is bounded by the same budget, ordered by scope and recency, and is not a complete inventory or relevance ranking. Read mandatory selected context and pull relevant index entries using their complete pull_arguments. A notes are fallible; verify before applying them. Search records exposure, not proven use.", "Search eligible memory in the configured scope. Read mandatory context and pull relevant sources with complete pull_arguments. Results are fallible; verify before use."),
  args: searchFields,
  async execute(args, context) { return executeSearch(args, context, false) },
})

export const prepare_note = validatedTool({
  description: profiledDescription("Inspect possible predecessors before a separate explicit note save or correction. Supply a short subject query, not the draft body or secrets. Uses ordinary retrieval, current access/scope checks and complete pull handles; empty results or search failures are not clearance to save. No automatic writes, replacement inference or authority changes.", "Search for possible predecessor notes before writing. Pull and compare full current sources; this tool never saves or authorizes a change."),
  args: {
    query: z.string().min(1).describe(profiledDescription("Short subject query including project and known identifiers; no draft body or secrets.", "Short subject query (project/identifiers); no draft or secrets.")),
    entities: entities.describe(profiledDescription("Explicit known file/symbol hints; not source identity or applicability proof. No automatic recent-file hints.", "Up to 16 known file/symbol hints; not applicability proof.")),
    context: searchFields.context,
    inspection_policy: searchFields.inspection_policy,
    available_tokens: searchFields.available_tokens,
    memory_budget_bytes: z.number().int().min(256).max(1000000).optional().describe(profiledDescription("Total preparation output plus receipt expansion allowance within available_tokens. Reserves the encoded preparation-field overhead; at least 256 receipt bytes must remain to attempt retrieval. Omit for the host default. Repeat exact values on retries; changed allowance needs a new UUID.", "Total preparation+receipt byte allowance within available_tokens.")),
    min_pull_bytes: z.number().int().min(1).max(24000).optional().describe(profiledDescription("Minimum charged receipt expansion allowance; requires memory_budget_bytes and cannot exceed memory_budget_bytes minus the encoded preparation-field overhead. Final preparation output must fit total minus reserve. Not plain body bytes or guaranteed successful retrieval. Repeat on retries; changing it needs a new UUID. No replenishment after pulls.", "Pull reserve in memory_budget_bytes minus preparation overhead.")),
    request_id: searchFields.request_id,
  },
  async execute(args, context) {
    if (args.query.trim() === "") throw new Error("INVALID_REQUEST: preparation requires a subject query")
    return executeSearch(args, context, true)
  },
})

export const history = validatedTool({
  description: profiledDescription("Inspect retained versions of a known record for comparison. Omit version for newest-first metadata; follow next_before_version as before_version. Supply a positive version for one exact body, without nonzero paging fields. Optional span selects a byte excerpt of that version and omits the full body; UTF-8 fragments use body_base64. Historical text and class do not establish current eligibility or authority; pull the current note before editing. The authenticated profile controls repository and destination; forgotten or excluded payloads refuse. No request UUID or expansion handle is needed. This read has its own output budget and does not spend index expansion credits; budget combined context across calls.", "Read retained versions for comparison. Historical content does not establish current eligibility; use the current source before editing. Pages and spans are partial reads."),
  args: { record_id: z.string().uuid(), version: z.number().int().min(0).max(2147483647).optional(),
    available_tokens: z.number().int().min(256).max(1000000).optional().describe(profiledDescription("Actual free input-context room in conservative UTF-8 bytes. May exceed the default for a deliberate larger history read, up to the configured host ceiling. Omit for the default; count prior reads separately.", "Free input room in UTF-8 bytes (256..host ceiling).")),
    memory_budget_bytes: z.number().int().min(256).max(1000000).optional().describe(profiledDescription("Optional output allowance for this history result: 256 through available_tokens or the configured default. Does not enlarge a receipt or change later reads.", "Output byte allowance (256..available_tokens) for this read.")),
    before_version: z.number().int().min(0).max(2147483647).optional(),
    limit: z.number().int().min(0).max(100).optional().describe(profiledDescription("Metadata page size; omitted or zero means 20", "Page size (max 100, default 20).")),
    span: z.object({ offset: z.number().int().min(0).max(65535), length: z.number().int().min(1).max(65536) }).strict().optional().describe(profiledDescription("Byte excerpt; requires a positive exact version", "Byte excerpt of exact version.")) },
  async execute(args, context) {
    const config = await settings("history", context)
    const { available_tokens, memory_budget_bytes, ...request } = args
    const { allowance } = readAllowance(config, available_tokens, memory_budget_bytes)
    return render(await call(config, context, ["history"], { ...request, repo: config.repo }), config, allowance)
  },
})

export const assessments = validatedTool({
  description: profiledDescription("Read an owned receipt's assessment history in ascending version order, including reasons, evidence IDs, observer, witness and method. Empty history returns []. Read before writing or interpreting an outcome; unknown acceptance does not mean zero memory value. A linked retrieval does not grant access to the host's assessment. The profile controls ownership, repository and destination. Returns no evidence bodies; at most 1000 versions, without pagination or silent truncation. The configured output budget applies.", "Read assessment history for a receipt owned by this profile. No evidence bodies are returned; read before adding a review."),
  args: { receipt_id: z.string().uuid() },
  async execute(args, context) {
    const config = await settings("assessments", context)
    return renderBounded(await call(config, context, ["assessments"], args), config)
  },
})

const assessmentResult = z.object({
  receipt_id: z.string().uuid(), version: z.number().int().positive(),
  witness: z.enum(["testimony", "instrumented"]), observer: z.string(),
})

export const assess = validatedTool({
  description: profiledDescription("Append a review to a receipt owned by the configured profile in its repository and destination. Read cairn_assessments first; expected_version is the latest reviewed version, or 0 for empty history. Choose a request UUID before writing and reuse complete arguments for retries. VERSION_CONFLICT requires reading and reconciling history. Agent reviews remain testimony; an owned retrieval is distinct from the host's task assessment. Returns identifiers and attribution without echoing the reason. A failed response may follow a committed write; retry the saved request.", "Append a review to an owned receipt after reading its assessment history. Reuse the exact request UUID and arguments for retries; reviews are testimony."),
  args: {
    request_id: z.string().uuid(), receipt_id: z.string().uuid(),
    expected_version: z.number().int().min(0).max(2147483647),
    task_outcome: z.enum(["accepted", "rejected", "not_attempted", "unknown"]).describe("Use unknown for uncertain acceptance; other outcomes require selected evidence IDs."),
    failure_domain: z.enum(["none", "binding", "capability", "task", "unknown"]),
    failure_kind: z.string().describe("Use an empty string for ordinary qualitative review with unknown outcome and domain."),
    error_signature_sha256: z.string().regex(/^[a-fA-F0-9]{64}$/).optional(),
    method: z.string().describe("Name the method used to review the task."),
    evidence_ids: z.array(z.string().uuid()).max(32).describe("Explicitly selected captured evidence IDs; [] is allowed for unknown outcome."),
    reason: z.string().describe("8-4000 trimmed characters. Record observations, alternatives, costs and uncertainty; source pointers here remain narrative."),
  },
  async execute(args, context) {
    const config = await settings("assess", context)
    const result = assessmentResult.parse(await call(config, context, ["assess-run"], args))
    return render({ ...result, request_id: args.request_id }, config)
  },
})

export const pull = validatedTool({
  description: profiledDescription("Pull a memory body using its complete pull_arguments. Optional span selects byte offset and maximum length for a partial A/B source; selected bytes and hashes appear in span, with record.body empty. Copy an index entry's summary_span into span to read its exact preview source bytes without omission markers. For receipts with source-opening binding enabled, partial reads can include a separate exact source_opening of up to 96 bytes. Binding is off by default for new receipts. Optional opening_bytes (1-768, requires span) overrides the prefix length; zero or omission uses the receipt policy. Pieces share the same source/version and budget and never overlap. An opening does not establish applicability. Instructions and marked competing positions require a whole pull. A marked pull returns the requested selection plus competing positions; read all of them. Use a new request UUID for a different range or opening size. STALE_HANDLE requires a fresh search. Shares the original receipt's expansion budget. Read the complete note before replacing its body.", "Pull a source with complete pull_arguments. Required and competing sources need whole reads; spans omit context. Stale handles require a fresh search."),
  args: { ...pullArgs, span: z.object({ offset: z.number().int().min(0).max(65535), length: z.number().int().min(1).max(65536) }).strict().optional(),
    opening_bytes: z.number().int().min(0).max(768).optional().describe("Exact same-source prefix override; requires span; zero uses receipt policy"),
    // Same name, type and API field as the MCP cairn_pull argument (core.ExpandRequest.Force), which has no description.
    force: z.boolean().optional() },
  async execute(args, context) {
    const config = await settings("pull", context)
    const result = await call(config, context, ["expand"], args)
    if (typeof result === "object" && result !== null && (result as { already_delivered?: unknown }).already_delivered === true) {
      // The CLI names its --force flag; a native caller re-reads with the force argument, as the MCP tool says.
      return render({ ...result, message: "already delivered in this session; pass force=true to re-read" }, config, config.max_tokens)
    }
    return render(result, config, config.max_tokens)
  },
})

export const pull_evidence = validatedTool({
  description: profiledDescription("Pull evidence attached to an expanded memory. Use its evidence ID and full-object expected SHA256 with the original receipt and handle. Optional span selects byte offset and maximum length, clipped at EOF; selected bytes and their checksum appear in span. Reuse the request UUID only for identical retries. Shares the expansion budget.", "Pull evidence from an expanded memory with its evidence ID and expected SHA-256. Optional spans are partial; reuse request IDs only for exact retries."),
  args: { ...pullArgs, evidence_id: z.string().uuid(), expected_sha256: z.string().regex(/^[a-f0-9]{64}$/),
    span: z.object({ offset: z.number().int().min(0).max(1048575), length: z.number().int().min(1).max(1048576) }).strict().optional() },
  async execute(args, context) {
    const config = await settings("pull_evidence", context)
    const outMax = effectiveOutputMaxBytes(config)
    const result = await call(config, context, ["expand-evidence"], args)
    if (outMax === 0) return renderBounded(result, config)
    return renderBounded(result, config, Math.min(config.tokens, outMax))
  },
})

export const remember = validatedTool({
  description: profiledDescription("Save explicitly selected knowledge as ordinary A testimony. Scope defaults to repository-wide; explicitly choose task or run for narrower applicability. Include source and verification context; never raw sessions or secrets. Reuse the request UUID for retries. Every note is readable by every enrolled agent, hosted models included; shareable is accepted and ignored. A documentarian receipt identifies a campaign proposal and its review status.", "Save selected knowledge as ordinary testimony. Include source and verification context; never save raw sessions or secrets. Every agent can read it. A documentarian receipt tracks the proposal."),
  args: { scope: z.enum(["repository", "task", "run"]).optional().describe(profiledDescription("Repository applies across tasks/runs. Task uses the host search task across runs; run uses its task and run. Labels come from settings or the native session. Choose explicitly; ordinary edits cannot change scope.", "repository (default), task, or run; edits cannot change scope.")), entities, request_id: z.string().uuid(), body: z.string().min(1), kind: z.string().optional().describe("Defaults to note"), shareable: z.boolean().optional(),
    pins: z.object({
      ...contextFields,
      valid_from: z.string().optional(), valid_until: z.string().optional(),
    }).strict().optional().describe(profiledDescription("Explicit applicability restrictions; all must match. Omit for unpinned guidance. Never inherited from search context. Edits cannot change pins.", "Explicit applicability pins; omit for unpinned. Edits cannot change.")),
  },
  async execute(args, context) {
    const config = await settings("remember", context)
    const scope = args.scope === "task" || args.scope === "run"
      ? searchScope(config, context) : { repo: config.repo, task_id: "*", run_id: "*" }
    if (args.scope === "task") scope.run_id = "*"
    return writeMemory(config, context, "create", { request_id: args.request_id, draft: {
      kind: args.kind ?? "note", body: args.body, scope,
      sensitivity: args.shareable ? "shareable" : "local", claim_type: "self", pins: args.pins, entities: args.entities,
    } })
  },
})

export const edit = validatedTool({
  description: profiledDescription("Revise a pulled active A note. Supply exactly one of body (text only), append (verbatim suffix including separating whitespace; combined body maximum 65536 bytes), replace ({old_text, new_text}: old_text must match one unique exact passage; all other text is preserved; empty new_text removes the passage if the note remains nonblank), set_sections (update or append 1-16 named Markdown '## Heading' sections; all other text and metadata are preserved), draft (complete replacement), or evidence_citations (replace source references; [] clears them). Text edits preserve citations; earlier versions retain their sources. Citations require captured source IDs and full-source digests and remain testimony, not qualification. Supply its ID, expected version, and a new request UUID. Preserve scope, sensitivity, pins, entities, relations and attribution except deliberately changed associations. Reuse exact arguments for retries; VERSION_CONFLICT needs fresh search/pull and reconciliation. Returns identifiers without echoing the body. A documentarian receipt tracks a proposed change to the target.", "Revise a pulled active A note with exactly one of body, append, replace, set_sections, draft or evidence_citations. Preserve unrelated content and reuse exact request arguments for retries; reconcile version conflicts. A documentarian receipt tracks the proposed edit."),
  args: { request_id: z.string().uuid(), record_id: z.string().uuid(), expected_version: z.number().int().positive(), body: z.string().min(1).optional(), append: z.string().min(1).optional(), replace: z.object({ old_text: z.string().min(1), new_text: z.string() }).strict().optional(),
    set_sections: z.record(z.string().min(1).max(128), z.string().min(1).max(65536)).optional().describe(profiledDescription("Update or append 1-16 named Markdown '## Heading' sections, as {heading: content}, while preserving all other text and metadata. Exclusive with other edit modes.", "Update/append 1-16 Markdown '## Heading' sections; keeps metadata. Exclusive.")),
    draft: z.record(z.string(), z.unknown()).optional(),
    evidence_citations: z.array(z.object({ evidence_id: z.string().uuid(), expected_sha256: z.string().regex(/^[a-f0-9]{64}$/),
      spans: z.array(z.object({ offset: z.number().int().min(0), length: z.number().int().positive() }).strict()).max(32).optional(),
    }).strict()).max(32).optional(),
  },
  async execute(args, context) {
    if ([args.body, args.append, args.replace, args.set_sections, args.draft, args.evidence_citations].filter(value => value !== undefined).length !== 1) throw new Error("INVALID_REQUEST: supply exactly one of body, append, replace, set_sections, draft or evidence_citations")
    const sectionCount = args.set_sections === undefined ? 1 : Object.keys(args.set_sections).length
    if (sectionCount < 1 || sectionCount > 16) throw new Error("INVALID_REQUEST: set_sections requires 1-16 section updates")
    const config = await settings("edit", context)
    if (args.evidence_citations !== undefined) {
      return writeMemory(config, context, "cite", { request_id: args.request_id, record_id: args.record_id, expected_version: args.expected_version, repo: config.repo, evidence_citations: args.evidence_citations })
    }
    if (args.set_sections !== undefined) {
      return writeMemory(config, context, "set-sections", { request_id: args.request_id, record_id: args.record_id, expected_version: args.expected_version, repo: config.repo, sections: args.set_sections })
    }
    if (args.replace !== undefined) {
      return writeMemory(config, context, "replace", { request_id: args.request_id, record_id: args.record_id, expected_version: args.expected_version, repo: config.repo, ...args.replace })
    }
    if (args.append !== undefined) {
      return writeMemory(config, context, "append", { request_id: args.request_id, record_id: args.record_id, expected_version: args.expected_version, repo: config.repo, body: args.append })
    }
    if (args.body !== undefined) {
      return writeMemory(config, context, "revise", { request_id: args.request_id, record_id: args.record_id, expected_version: args.expected_version, repo: config.repo, body: args.body })
    }
    if ((args.draft?.scope as { repo?: unknown } | undefined)?.repo !== config.repo) {
      throw new Error("AUTHORITY_DENIED: edit draft must use the configured repository")
    }
    return writeMemory(config, context, "edit", args)
  },
})
