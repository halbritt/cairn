# Inspect retained record history

Use history to compare a saved procedure with its earlier wording, inspect who
wrote each version, or review a correction across sessions. The existing record
versions stay in PostgreSQL; this read does not create another archive.

With the ordinary profile provisioned for the repository and destination:

```sh
cairn agent --token-file /path/to/ordinary-agent.token history <<'JSON'
{"record_id":"RECORD_UUID","limit":20}
JSON
```

Replace `RECORD_UUID` with the identifier returned by capture, search or pull.
The response has `historical: true`, the record's current version/class/lifecycle,
and a newest-first `versions` list. Entries include the original version number,
class, kind, scope, authenticated writer, witness, timestamp, payload availability,
and SHA-256/UTF-8 byte size of available bodies. Metadata pages omit body text.

The default page size is 20; `limit` accepts 1–100 (zero also selects the default).
When `more` is true, pass `next_before_version` as `before_version` to continue.
The cursor is exclusive, so appending a newer revision does not shift older entries
between pages. Each page has its own consistent snapshot; its `current_version`
may advance. Missing or pruned versions are not reconstructed, and version numbers
can have gaps. An empty terminal page has `more: false`.

Request one exact retained body when it is needed:

```sh
cairn agent --token-file /path/to/ordinary-agent.token history <<'JSON'
{"record_id":"RECORD_UUID","version":1}
JSON
```

Exact-version mode returns one entry with `body`; do not combine it with nonzero
`limit` or `before_version`. The body limit remains 65,536 bytes. A missing exact
version returns `NOT_FOUND`. The source hash describes the returned original body,
while `current_version` describes the record now. Pull the current note before
editing; an earlier version is useful comparison material, not a replacement for
the current compare-and-swap input.

## Read a passage from an earlier version

For a long earlier note, add an explicit byte span to the exact-version request:

```json
{"record_id":"RECORD_UUID","version":1,"span":{"offset":4096,"length":1024}}
```

The returned version omits `body` and includes `span`. Its `offset` is the requested
start, `end` is exclusive, and `total_bytes` describes the complete historical body.
Follow `end` as the next offset while it is below `total_bytes`. Offsets count
UTF-8 bytes, not characters; the source is the requested version, even when the
current note has a different length. Offset must be 0–65,535 and before the end of
that body; length must be 1–65,536. Only EOF clips the requested range. A span
without a positive exact version, invalid bounds or an offset at EOF refuses with
`INVALID_REQUEST`.

`span.body` contains valid UTF-8 text. When the selected bytes split a character,
`span.body_base64` carries the exact bytes instead. `span.sha256` checks the selected
bytes; the version's `body_sha256` and `body_bytes` still describe the complete
original body. Version, class, attribution and associations remain historical.
No whole-body text is returned alongside an excerpt.

These arguments work through the CLI/API and native history tool; omitting `span`
retains whole-body and metadata behavior.

The library method is `Store.History(ctx, RecordHistoryRequest, Destination)`.
The Unix API exposes `POST /v1/history` through `Client.Call`; the direct local
operator command `cairn history` accepts the same request JSON. API readers need
no database credentials. An optional `repo` in CLI/API requests also requires
the record to belong to that repository; it cannot widen profile authorization.

## Native tools

MCP and native OpenCode expose `cairn_history` with the same `record_id`,
`version`, `before_version`, `limit` and optional `span` arguments. Native tools also
accept `available_tokens` and `memory_budget_bytes` for a deliberate larger read.
For example, after obtaining a
record ID through search or capture:

```json
{"record_id":"RECORD_UUID","limit":1}
```

Read the returned version metadata, then supply the desired positive `version`
without paging fields to inspect its exact body. The tools fix `repo` from host
configuration and refuse caller overrides. OpenCode checks its `cairn_history`
permission. The read requires neither a request UUID nor an index handle.

When a whole historical body exceeds the automatic default, declare actual free
context and an output allowance explicitly, without changing the source version:

```json
{"record_id":"RECORD_UUID","version":1,"available_tokens":160000,"memory_budget_bytes":150000}
```

These two fields govern native-tool output only; they are not forwarded to the
history API or CLI request. Room must be at least 256 UTF-8 bytes and no greater
than the configured host ceiling; the memory allowance cannot exceed declared
room. Omitted fields preserve the host default. A larger read changes neither
future defaults nor receipt credits, repository scope, destination or access
checks. Count prior reads and host-added metadata against remaining context.

Add `cairn_history` to any explicit client tool allowlist or permission policy
(such as Codex `enabled_tools` or OpenCode permissions); `cairn codex-config`
includes it in generated configurations.

Each result must fit its declared or default memory allowance, including the serialized
MCP envelope where applicable. An oversized result returns `BUDGET_REFUSED`
without a saved read receipt. Reduce the metadata page size or obtain sufficient
room within the configured ceiling for an exact body, or request an explicit passage. Excerpts
also have to fit the configured room; the tools do not silently truncate results.
Historical inspection does not replace current search/pull before an edit.

## Access and meaning

Current repository authorization and sensitivity govern the history read. A
hosted profile cannot inspect a local-only record, even when it knows the UUID.
The profile supplies the destination; request JSON cannot override it. Each
returned version must belong to the same authorized repository. Tombstoned records
return `PAYLOAD_UNAVAILABLE`. An excluded older payload is listed as unavailable
without a body hash or size; requesting its body also refuses. Restore admission
gates this read as it does ordinary record inspection.

The record is held against concurrent edits/forgetting during the transaction.
An operation that conflicts with that snapshot can fail; retry this read to obtain
current history. Responses are not persistently cached and add no use observation
or mutation receipt. This is direct inspection with per-call limits, like `get`;
it does not consume an index handle's expansion credits. The host must budget
the context it chooses to read across calls.

Version classes are reported as originally written. Neither a historical B/C class
nor an old instruction grants present authority. Use current compilation for
current consequential decisions; this endpoint supplies no grant chain, current
eligibility result, launch permission or task-value judgment.
Historical excerpts may inspect any retained class already available to this
reader. They do not satisfy current instruction delivery: current instruction and
competing-position pulls still require complete bodies.

## Compare two retained versions (`history-diff`)

Use `cairn agent history-diff` to compare two explicit positive versions of one
record within your profile's authorized repository and destination:

```sh
cairn agent --token-file /path/to/ordinary-agent.token history-diff \
  --record RECORD_UUID --from 1 --to 2
```

You can also pass one JSON object on stdin (`{"record_id":"RECORD_UUID","from_version":1,"to_version":2,"repo":"REPOSITORY","max_bytes":131072}`). When you supply arguments, the command leaves interactive terminal input alone.
It rejects redirected JSON alongside arguments and checks redirected input
up to the same byte limit as a history request.

Guarantees and constraints:

- **Separate snapshots with recheck:** `history-diff` performs two exact
  authenticated `history` calls (one per requested version) followed by a
  metadata-only recheck of both versions (`before_version = v + 1, limit = 1`).
  Each call uses its own `RepeatableRead` snapshot, so output marks
  `separate_snapshots: true`. A difference in availability, digest, byte
  length, writer, witness, class, kind or timestamp at recheck aborts the
  comparison without partial output. Changes after a version's recheck
  can escape detection, even while the other version is being checked.
- **No replacement, winner, or conflict inference:** output reports only the
  two versions' metadata (`version`, `class`, `kind`, `written_at`,
  `observed_writer`, `witness`, `body_sha256`, `body_bytes`), current record
  headers as returned (`current_version`, `current_class`,
  `current_lifecycle`), and bounded unified hunks (`note: "no text change"` when
  both versions share the same text, such as superseded copies). It never calls
  supersession, conflict, or replacement lookups, and leaves the current-only
  browser untouched.
- **Uniform refusal for settled access decisions.** Forgotten records, excluded or
  missing sides, wrong repositories, hosted requests against local records,
  cross-repository version mismatches, and UUID-scoped coordination envelopes
  (`coordination/<UUID>` or `coordination-result/<UUID>`) fail with one uniform
  `NOT_FOUND` (`"version pair unavailable"`) without leaking any body, digest,
  byte count, hint, or existence signal. A concurrent store change can
  instead produce a storage error, still without partial output.
- **Bounded work and output:** line count per side (max 4,096, including
  a final empty line after a newline, even for identical bodies), edit distance
  (max 2,048), and serialized JSON envelope size (default 131,072 bytes via
  `--max-bytes`, floor 512, ceiling 262,144) refuse with `BUDGET_REFUSED`
  instead of truncating output.
