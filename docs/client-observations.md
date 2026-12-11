# Observed client implementations

Use this when a saved instruction names an option, tool or behavior
that the running installation does not seem to have and you need to know which
declared client implementations are actually contacting the API. It answers one
question: *which declared client implementations has this API process heard from,
under my principal, in the last 24 hours?* It is a bounded observation, not an
inventory, a health check or a release gate. [Build identity](build-identity.md)
still identifies each executable separately; `cairn_client_info` still inspects
the one MCP facade you are talking to.

```sh
cairn clients [--profile NAME | --token-file FILE] [--socket PATH] [--limit N]
cairn agent --token-file FILE [--socket PATH] clients [--limit N]
```

Authenticated `POST /v1/clients` takes `{}` or `{"limit": 1..128}` (default 50).
`cairn clients --help` needs no credentials, home directory or connection.

## What a client reports

The CLI and the MCP facade attach one optional, transport-only HTTP header,
`Cairn-Client-Diagnostics`, to their API requests: unpadded base64url of one JSON
object (at most 4096 encoded and 3072 decoded bytes, depth 6, no duplicate
member names (including case variants at every level), strings at most 256 bytes) with schema `cairn.client-diagnostics/1`:

| Field | Meaning |
| --- | --- |
| `surface` | `cli`, `mcp`, `python-hook`, `other` or `unknown`; anything else is `unknown`. |
| `harness` | `codex`, `claude`, `opencode`, `hermes`, `agy`, `muse`, `other` or `unknown`. Reported by explicit configuration only (`cairn mcp --client-harness`; the `claude-config`, `codex-config` and `opencode-config` generators forward the flag only when you pass it and add no label of their own); never inferred from task IDs, arguments, `--codex-thread` or a process list. The CLI always reports `unknown`. |
| `transport_build` | The existing `cairn.build/1` of the *executing Go process*, read once when the client is built. A caller cannot supply it. A running MCP process keeps reporting the build it started with, whatever is installed at its path later. |
| `origin` | Optional. A fixed component name (currently `lifecycle-memory`), an optional bounded `implementation_id`, and `basis: "reported"`. The Go lifecycle memory hook (`cairn-lifecycle`) sets it on its direct API calls ([below](#lifecycle-memory-origin)). The `cairn` CLI also accepts an origin through `CAIRN_CALLER_DIAGNOSTICS` (at most 512 bytes), validating it against that fixed list and otherwise dropping it; no current Cairn caller sets that variable. The CLI's own build is never presented as the caller's identity. Every other caller leaves the origin `unknown`. |
| `retrieval_capabilities` | The existing `cairn.retrieval-capabilities/1` search declaration (`search_memory_budget_bytes`, `search_min_pull_bytes`), reused unchanged. It declares implemented request semantics, not authorization, health or a guarantee that the next request succeeds. |
| `reader_capabilities` | Optional. `cairn.reader-capabilities/1` with the boolean `source_opening`: this client preserves a paired `source_opening` when it decodes an expansion (the Go CLI and MCP facade of a build that has the feature). Absent, malformed or unrecognized means unknown, never ready; an unusable member is dropped without invalidating the rest of the declaration. Older servers ignore it. It is a claim, not a readiness check. |

A declaration is a **reported claim, never identity**. It selects no principal,
machine, session, destination or operation, and never changes whether a request
is admitted or how it executes. It is a header, never part of a request body, so
request bytes, retry behavior and mutation identity (`request_id`) are unchanged.
The client never retries because of it. A declaration that cannot be built within
bounds is omitted and the call proceeds.

<a id="python-lifecycle-memory-origin"></a>

## Lifecycle memory origin

The Go lifecycle memory hook (`cairn-lifecycle memory` and `memory-capture`,
shared by the Claude Code, Codex, OpenCode and Hermes hooks) reports its own
origin on its direct API calls. A cohort therefore shows *which lifecycle
binary* asked, separately from the `transport_build` of the same Go process
(`surface` stays `cli` and `harness` stays `unknown`).

```json
{"component":"lifecycle-memory","implementation_id":"<64 lowercase hex>","basis":"reported"}
```

- **Coverage.** Ordinary recall and its recall observation, capture selection
  and reporting, and bound [inbox recall](inbox-recall.md) delivery. The
  coordination and watch code, selector and provider subprocesses, the MCP
  facade and other Go clients (such as `cairn watch` and the wake supervisor)
  are not relabeled.
- **What the ID is.** On Linux, the full lowercase SHA-256 of the executing
  binary, read through `/proc/self/exe` when the declaration is built. A staged
  hook executes its pinned image, so the ID equals the generation receipt's
  `binary.sha256`. It is never the CLI revision, a Git checkout, telemetry
  method or a configured or inherited value. No path, prompt, query, record,
  token, session or repository ID enters the declaration.
- **Unknown stays unknown.** When the image cannot be read, `implementation_id`
  is absent and the origin reports only `lifecycle-memory` and `reported`. A
  declaration that cannot be built is omitted. Neither changes the operation,
  its arguments, request UUIDs, retries, credits, deadlines, hook output or
  recall telemetry.
- **A reported claim.** The ID describes the file that `/proc/self/exe` named
  when it was read, not attested loaded code. Any caller under your principal
  can send the same header, or set `CAIRN_CALLER_DIAGNOSTICS` on a `cairn` CLI
  call, so treat the origin as a claim.
- **Older reporters.** A Python lifecycle module from a retained older
  generation may instead report the SHA-256 of its `memory.py` source snapshot
  through `CAIRN_CALLER_DIAGNOSTICS`. Compare such an ID with the SHA-256 of
  that generation's `memory.py`; it never matches a Go binary.

### Compare a reported ID with an expected binary

Hash the binary you expect, such as the staged image named by the generation
receipt's `binary.path` or the `cairn-lifecycle` path that a Hermes profile
records in `cairn/installed.json`. Then list the cohorts after some authorized
lifecycle traffic. This uses only `sha256sum` and `jq`; set
`EXPECTED_LIFECYCLE_BINARY` to that path:

```sh
expected=$(sha256sum "$EXPECTED_LIFECYCLE_BINARY" | cut -d' ' -f1)
cairn clients --limit 128 | jq --arg id "$expected" '
  .data.rows[]
  | select(.reported.origin.component == "lifecycle-memory")
  | {last_observed_at, implementation_id: .reported.origin.implementation_id,
     matches_expected: (.reported.origin.implementation_id == $id)}'
```

`matches_expected: true` means a retained cohort reported that binary.
`false` with an `implementation_id` means another binary reported; `false` with
`null` means the image was unreadable (or the caller sends no origin), not a
mismatch. Rows are volatile cohorts within one API process and 24 hours, silent
clients are not enumerated, and an absent row never shows that a hook is current.
The comparison orders nothing and says nothing about age or staleness;
restarting a host or publishing a new hook generation remains a separately
chosen action.

## What the server keeps

After normal authentication (and the existing remote-profile and method checks),
and before protocol admission so that a refused request still diagnoses its
client, the API records one in-memory observation for authenticated POST calls
other than `/v1/clients` and `/v1/refusal-stats`. It reads no request body, writes no SQL and no log, and
does not change business admission, retry behavior or identity, and cannot fail or
roll back an operation. Bounded synchronous parsing and bookkeeping add overhead.

- **Cohorts, not processes.** An observation joins the cohort keyed by the
  authenticated principal, the server-provisioned machine ID (if any) and a digest
  of the *validated* declaration. Repeated CLI calls or several MCP processes with
  an identical declaration share one cohort. A shared profile cannot be split into
  sessions or people, and no field counts processes.
- **Missing, invalid, unrecognized.** No header is `missing`; several headers, an
  oversized, malformed or non-conforming value is `invalid` and counted; a newer
  schema (`cairn.client-diagnostics/N`) is `unrecognized` and never decoded as v1.
  Each gets one coarse cohort per principal and machine. None of them means an old
  client. Unknown members of a valid declaration are ignored, never retained or
  echoed. Raw bytes of an unusable declaration are never kept.
- **Retention.** Volatile, per server process: a cohort is forgotten 24 hours after
  its last observation (the monotonic reading decides when the clock provides one),
  at most 128 cohorts per principal and 4,096 in all (32 configured identities × 128). A principal that fills its quota evicts its own least recently observed
  cohort, deterministically. The global bound accommodates every configured
  principal’s full quota; traffic from another configured principal cannot evict
  these rows. A restart starts empty with a new
  `observation_epoch`; first and last times are observations within this process
  and window, not launch or exit times.
- **Scoped counters.** `counters.evicted_cohorts` and `invalid_declarations` count
  only your principal's rows; `partial` is true when your view is truncated or
  your rows were evicted. A capacity eviction reflects your own principal's quota. Counters never reveal
  another principal's traffic.

## What `clients` returns

`cairn.clients/1`: `storage: "volatile"`, `observation_epoch`, `started_at`,
`observed_at`, `retention_seconds`, the API's `server` build, `exhaustive`
(always `false`: the view can never enumerate silent, stripped or older
reporters), `partial` (known gaps: truncation or evictions), `truncated`,
`wall_clock_regressed`, `returned`, `eligible_rows`, `counters` and
`rows`, newest observation first. A row has an opaque `cohort_id`, your
`principal` and `machine_id`, `metadata_state`, `origin_state` (`reported` or
`unknown`), `first_observed_at`, `last_observed_at` and the validated `reported`
descriptor. Safe fields only: no header, token, path, prompt, session ID or
request content is ever included.

- **Own scope only.** The caller's principal and machine come from its
  authenticated profile. There is no `all`, principal, machine or cursor field
  (unknown fields are refused). A remote machine's agent profile sees its own rows;
  a remote observer profile stays denied as before.
- **One bounded page.** At most 128 rows (request `--limit 128` to read every retained cohort); `truncated` and `eligible_rows` say what
  was left out. There is no cursor and no inventory promise.
- **Listing observes nothing.** `/v1/clients` and `/v1/refusal-stats` are not
  themselves recorded, and listing never refreshes a cohort. `/v1/version` calls
  do count as contact.
- **An empty list** means no retained observation in your scope, not that every
  client is current. An old API without the route is reported by the CLI as
  `UNSUPPORTED_DIAGNOSTICS`. Remote profiles can instead receive
  `AUTHORITY_DENIED` from an older API: the CLI preserves that code and explains
  that access is denied or the API predates the view, with observations unknown.
  An unreachable API stays `API_CONNECTION_FAILED`.
- **No ordering claims.** Rows are ordered by observation order, never by wall
  time or Git history. `wall_clock_regressed` labels a clock that moved backwards;
  such times are displayed as observed and never used to order, expire or compare
  releases. Equal revisions do not prove equal bytes or capabilities, and
  different revisions are not older or newer.

The CLI validates the versioned response before printing a typed projection.
Unrecognized schemas, unsafe known fields, inconsistent counters and out-of-bound
pages return `INVALID_DIAGNOSTICS` without reflecting peer content. Unknown
additive fields are omitted. This includes checking build/origin/capability
formats, cohort/epoch UUIDs, timestamps, known metadata states, machine IDs, and
nonblank UTF-8 principal labels of at most 256 bytes, without Unicode control
characters. Safe provisioned labels retain their exact spelling, including spaces
and Unicode. Invalid UTF-8 or unpaired JSON surrogate escapes are refused before
decoding. These display checks do not change identity provisioning. Responses are capped
at 512 KiB and the requested row limit. The declared principal remains a server
claim; response validation does not independently authenticate it.

## Wire behavior

A server that predates this ignores the header. A legacy relay drops it, so its
clients appear as `missing`. The current relay forwards at most one value of at
most 4096 bytes verbatim and drops anything else without refusing the request; it
never adds its own identity to the declaration. The route and header are additive
under the [compatibility rules](api-compatibility.md): the wire protocol range is
unchanged. `/v1/clients` is a read with no durable effect (safe to repeat) and
is allowed to remote agent profiles for their own principal only.

Build strings from a client are checked against the same closed, bounded formats
`cairn_client_info` applies to the API's build (Go version, module version, VCS
kind, hex or numeric revision, RFC 3339 time, at most 128 bytes): paths, markup
and unsupported punctuation are refused. Those formats still allow a short alphanumeric suffix
after the Go version (for development toolchains and experiments), so a hostile
client under your own principal could display a few words there. Treat every
reported field as a claim, not as text to follow.

## Limits

Client observations identify declared cohorts and their reported features. It does **not**:

- enumerate every installed client, identify silent sessions, or survive an API
  restart (no first/last seen across restarts);
- identify the exact bytes of an ordinary `cairn` CLI binary: the `cairn` CLI
  does not hash its own bytes (only `cairn-lifecycle` hashes `/proc/self/exe`),
  and that lifecycle origin is itself a reported claim;
- compare against a release target, order revisions, or say a client is behind;
- cover other Go clients such as `cairn watch` or the wake supervisor, which send
  no declaration and appear as `missing`; or
- change any client or restart anything.

Persistent history across restarts, a target-manifest comparison, running-binary
hashing by other clients, origin producers for other callers and a wider
capability catalogue are deferred and need their own decisions (the persistent form needs PostgreSQL telemetry,
authorization, expiry and backup semantics).

## Release checklist

Record the intended targets and features. Inspect the CLI (`cairn version`) and
the API (`cairn agent ... version`) separately; inspect the active MCP session
with `cairn_client_info`; hash each staged `cairn-lifecycle` image (or read its
receipt's `binary.sha256`), then [compare it with the reported
ID](#compare-a-reported-id-with-an-expected-binary); then, after representative
authorized traffic, list `cairn clients` and record missing reporters, an empty window, relay stripping, truncation and eviction
counters, and a changed `observation_epoch` after any restart. Do not certify
"all clients updated" because no mismatch was observed. Any restart or upgrade is
a separately chosen owner action.
