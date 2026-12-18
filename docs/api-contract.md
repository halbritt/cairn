# Agent API contract

[`api/openapi.json`](api/openapi.json) is the machine-readable contract for
Cairn's agent API: the local Unix socket and the central network listener that
relays forward to. It is an OpenAPI 3.1 document using JSON Schema 2020-12. It is
generated from source; do not edit it by hand.

```sh
make contract   # regenerate docs/api/openapi.json
make check      # fails if the committed contract is stale
```

`go test ./internal/apicontract` also runs the drift check. With
`CAIRN_TEST_DATABASE_URL` set (as `make test-integration` does), it also runs
conformance tests against real handlers.

## How it is generated

`internal/apicontract` reads the declarative operation catalog
(`localapi.Operations()`) and type-checks the non-test files of `localapi` that
the default build selects (`go/build` file matching, so build-tagged variants
such as `cairn_protocol_min2` are excluded) with `go/types`. No hand-kept route
inventory is involved.

- **Routes.** Every catalog entry is one `POST /v1/OPERATION` route. Its
  request and response types are the Go types the entry was bound with
  (`bindStore`, `bindDestination` or `bindOperation` in `localapi`); an entry
  whose method, path or source file breaks that convention stops generation.
  The same entry drives the HTTP mux, the remote allowlist, the request body
  limit, the `cairn agent` subcommand table and its offline help, and, for
  store-bound entries, the operator CLI's shared JSON commands through
  `localapi.Invoke`, which decodes with the same `DecodeRequest` as the HTTP
  adapter.
- **Schemas.** Go types are mapped by `encoding/json` rules: json tags,
  `omitempty`/`omitzero`, `-`, embedded-struct promotion and conflict
  resolution, and `,string`. `time.Time` is a `date-time` string,
  `json.RawMessage` and interfaces accept any value, and `[]byte` is base64. Nil
  pointers, slices and maps are `null`. A type with a custom JSON or text
  marshaler stops generation until someone writes an explicit schema for it.
- **Errors.** `x-cairn-errors` combines the shared `internal/refusal` HTTP mappings with
  every literal `writeError(w, status, code, ...)` call, including the relay's
  transport errors. `x-cairn-store-codes` lists every literal store error code in
  `core` and `localapi`. A store code that serveJSON does not map is returned with
  `x-cairn-default-error-status` (422). Some codes are built at runtime, so the
  set is open: clients must treat any unknown code as a refusal with that code.
- **Classifications.** For each operation the contract records:
  - `x-cairn-remote`: the live remote allowlist, read through
    `localapi.RemoteOperation` and `localapi.RemoteSessionOperation`:
    `allowed`, `denied`, or `session` (allowed only with session headers).
  - `x-cairn-remote-roles`: the roles a remote profile may call it with.
  - `x-cairn-local-roles`: the roles a local (non-remote) profile may call it with.
  - `x-cairn-requires-local-destination`: the entry's `RequiresLocalDestination`
    guard, enforced before its handler runs.
  - `x-cairn-session-headers`: whether session headers are optional or
    forbidden.
  - `x-cairn-request-limit-bytes`: the value of `localapi.RequestBodyLimit`,
    the entry's own limit or the 128 KiB default.
  - `x-cairn-retry`: the retry class; see below.
- **Headers.** `x-cairn-request-headers` lists every header the server reads
  from an incoming request, whether by literal or constant name, including
  names passed to helpers with `r.Header`. Generation fails if one of them is
  not documented as a parameter or as the bearer scheme.

## Two request views

The request body schema describes the decoder's **accepted structural view**.
Every ordinary field is optional and nullable. Unknown fields are refused, and a top-level
`null` decodes as an empty request. `x-cairn-canonical-request` is the
**canonical** shape that clients should send. Some wire-level decoder behaviors
are not captured by validation of an already-parsed JSON value:

- keys match case-insensitively (`{"RECORD_ID": ...}` works);
- duplicate keys are processed in wire order; later scalar values replace
  earlier ones, while nested struct/map values can merge;
- raw invalid UTF-8 and unpaired Unicode surrogate escapes are refused before
  decoding (`400 INVALID_REQUEST`). Validation of a parsed JSON string alone
  does not establish this wire property; see the local API Unicode tests;
- an absent field and `null` both decode as the Go zero value, and then fail or
  succeed on the operation's own validation.
- Go integer fields require integer lexical syntax: `1.0` and `1e0` are
  refused even though JSON Schema treats them as integers. Generated bounds
  reflect the Go integer width, including the generator host's `int` width
  (64 bits on supported amd64/arm64 hosts). JSON validators using floating-point
  numbers can lose precision near 64-bit limits; the Go decoder remains final.
- The protocol guard additionally requires canonical positive decimal syntax
  and is never nullable. Its lexical form and duplicate-key rules are checked
  before the ordinary decoder.
- Base64 content and date-time formats require validators with the respective
  assertions enabled; annotations alone do not enforce Go decoding. Go byte
  slices also accept numeric arrays, represented in the accepted view.

Collection elements can be null as permitted by Go decoding. Fixed Go arrays
accept short input (zero-filled) and ignore surplus elements; canonical output
has the exact declared length. Clients should use canonical field spellings,
unique keys and canonical number syntax.

The schema describes structure. Domain constraints are not schema guarantees,
and they are checked after decoding by core validators and store state. Examples
are canonical UUIDs, length bounds, enumerated strings such as `kind`,
`sensitivity` and `state`, record existence, leases, sessions, collection and
destination eligibility, and restore fences. A request that matches the schema
can still be refused, typically with `INVALID_REQUEST` (400) or a 409 state
code.

Responses use the canonical view. Fields without `omitempty` are always present.
Response schemas stay open to additional properties, because new response fields
are compatible additions and clients must ignore fields they do not know.

The version response's optional `retrieval_capabilities` object is a narrow,
versioned search declaration. The generated schema records its required boolean
fields; [build identity](build-identity.md) specifies the recognized schema,
256-byte bound, duplicate rejection and reserve-implies-cap constraint applied
by `cairn_client_info`. Unknown declarations do not establish support. This
additive response field leaves the existing wire-protocol version unchanged.

The independent optional `source_opening_capabilities` sibling
(`cairn.source-opening-capabilities/1`, required booleans `reader_guard` and
`receipt_binding`) reports whether the server guards paired source-opening reads
and whether new context-index receipts for the authenticated principal bind the
policy now. It leaves `retrieval_capabilities` unchanged; see
[source openings](note-span-openings.md#capability-declarations-and-reader-readiness).

The independent optional `query_input_capabilities` sibling declares the closed
`cairn.query-input-capabilities/1` contract. Its required boolean
`indexed_semantic_query_v1` enables explicit `semantic_query` for indexed compile
when true. A well-formed known declaration also establishes backend-free schema20
replay when false. It does not declare worker health or relevance. Missing, malformed,
duplicate and future declarations establish neither. Explicit clients require the
new response schema after submission and never retry/downgrade an ignored input.
See [semantic discovery](semantic-discovery.md) for input bounds and retention.

The independent optional `preview_capabilities` sibling declares
`cairn.preview-capabilities/1` with the required boolean `entities_omitted`.
Only an exact positive declaration (at most 256 bytes, no duplicate or unknown
fields) permits a marker-aware adapter to send `compact_preview_entities: true`
on a context index. Absent/false request flags preserve the full-entity v1
presentation. This leaves the strict retrieval-capabilities reader unchanged.
See [preview compatibility](preview-qualifier-limit.md#replay-and-compatibility)
for cached facade choices and rollback/retry behavior. Generic API clients do
not opt in on behalf of their callers.

The independent optional `inspection_capabilities` sibling declares
`cairn.inspection-capabilities/1` with the required boolean
`first_fitting_whole_v1`, indicating search allocation policy support separately
from `retrieval_capabilities`.

The independent optional `recall_window_capabilities` sibling declares
`cairn.recall-window-capabilities/1` with the required boolean
`shared_window_v1`, indicating support for per-context-window recall byte
allowances without changing `retrieval_capabilities`. See
[recall window](recall-window.md).

The optional `write_capabilities` sibling declares `cairn.write-capabilities/1`
with `writer` (`true` when the server reads the `Cairn-Writer` header) and
`workstream_checkpoint` (`true` when the `workstream-checkpoint` operation is
served). See [memory write routing](memory-write-routing.md).

## Event admission contract

The event catalog in `localapi/agent_events.go` binds `event-pressure`,
`event-fanout`, `event-admission-preview`, `event-closures` and
`event-close-replies` to their store types. The first four are read operations;
closing replies uses request-ID idempotency. Collection-wide inspection, policy
configuration, refusal counters and closure reconciliation are operator CLI
commands and are not routes in this contract.

Error envelopes have an optional typed `admission` object only for
`EVENT_ADMISSION_REFUSED` and `CLOSURE_RESERVE_FULL`. It contains `dimension`,
`policy_revision`, `retry_after_seconds` and `retryable`, without private
recipient identities, counts or remaining capacity. Both codes map to HTTP 429
and CLI exit 4. `CLOSURE_UNRECONCILED` and `RATE_UNRECONCILED` map to HTTP 409
and exit 4, without typed admission detail. The server also emits a positive
`Retry-After` hint; the relay preserves the JSON body but does not forward that
header. Clients must use the JSON hint when operating through a relay.

The generated contract describes the fields, not the transactional guarantees:
publication refusal rolls back its effects, a committed same-intent retry does
not spend rate tokens again, and a preview never reserves capacity. Those
contracts are exercised by the admission and closure suites listed in
[testing](developer/testing.md#event-admission-coverage). Transport tests in
`localapi/event_admission_transport_test.go` and
`cmd/cairn/event_admission_transport_test.go` cover the typed error path and the
exact code allowlist. See [event admission](event-admission.md) for policy,
accounting and retry semantics.

## Requests

- **Method and path.** Every operation is `POST /v1/OPERATION` with one JSON
  body and `Content-Type: application/json`. Requests without POST get 405.
- **Authorization.** `Authorization: Bearer TOKEN`, at most 512 bytes. The
  token's configured profile fixes the principal, collection, role (`agent` or
  `observer`) and destination (`local` or `hosted`). No request field changes
  them.
  - Both destinations can read eligible records in authorized collections.
    Legacy `sensitivity` values no longer restrict delivery.
  - Operations marked `x-cairn-requires-local-destination` refuse hosted
    profiles with 403.
- **Remote profiles.** A profile marked remote may call only operations whose
  `x-cairn-remote` is `allowed`, and only with a role listed in
  `x-cairn-remote-roles`. An operation marked `session` (`event-next`) is
  allowed only when both session headers are present. The session must be
  registered to that remote profile and current, otherwise the call returns
  `NOT_FOUND` or `STALE_SESSION`. Without them it returns 403. This is
  enforced on both the network listener and the Unix socket. The network listener refuses every profile that is not remote.
- **Session headers.** `Cairn-Agent-ID` and `Cairn-Execution-ID` together act as
  a registered session's inbox. A replaced or restored execution gets
  `STALE_SESSION`. The headers are forbidden on `agent-*` directory operations,
  which return 400.
- **Limits.** Request bodies are limited per operation. Responses are limited to
  `x-cairn-limits.response-body-bytes` (8 MiB). The server spends at most 30 s
  per request.

## Retry classes

Relays never replay a request. If a call's outcome is unknown, the relay
answers `UPSTREAM_UNCERTAIN` (504). `UPSTREAM_UNAVAILABLE` (502) means the relay
sent nothing. After a failure, the caller applies the operation's
`x-cairn-retry` class:

| Class | Meaning |
| --- | --- |
| `read` | No durable effect; repeat freely. |
| `request-id` | Keyed by `request_id`. Repeat only with the same ID and identical arguments; a committed result is returned again. A different body under the same ID gets `IDEMPOTENCY_CONFLICT`. |
| `idempotent` | Repeating has the same effect as one call (presence heartbeat, leave, worker heartbeat). |
| `lease` | Keyed by delivery and lease. A repeat after success gets `STALE_LEASE`, which does not prove failure; inspect event status. |
| `no-key` | Durable effect with no retry key (`event-next`, `claim-run`). Do not repeat automatically; inspect state first. |

An operation whose request has `request_id` is classified `request-id`. Every
other operation must be listed in `internal/apicontract/retry.go`, or
generation fails.

## What the tests establish

The tests with no database check that the committed file matches a fresh
generation, that generation is deterministic, and that every operation has a
remote, retry and limit classification. They also pin decisions that matter for
retry safety and check the two request views on sample messages.

With a disposable database, `conformance_test.go` checks the contract against
the real handlers. It also checks the protocol header, relay header and body
guard cases against both the server and the contract, and confirms that the
same `request_id` sent with and without protocol metadata commits one record.

- It validates real success and error replies from representative operations
  strictly against the generated schemas; the error code must also be in the
  inventory. The operations are version, create, get, history, index, agent
  register, heartbeat, directory and resolve, event publish, list, metrics,
  subscribe and watch, session readiness, `session-delivery-observe`,
  `event-inspect`, `handoff-request-status`, `preview-retract`, `refusal-stats`,
  `event-next`, and the `team-*` and `ledger-*` coordination operations.
- For every operation, it checks that an unknown field is refused by the
  decoder, that `null` and `{}` pass decoding, that a body over the documented
  limit is refused, and that case-insensitive keys work.
- For every operation, it calls the real server to check the remote allowlist
  (agent and observer), the refusal of local profiles on the network handler,
  the local-destination guards and the session-header rule.

The tests do not establish that every field of every response type occurs in
practice, or that every documented error is reachable. They also do not model
the domain constraints described above.

## Protocol version

`x-cairn-protocol` records the default build's supported range (`min`, `current`),
the `Cairn-Protocol` and `Cairn-Relay-Protocol` headers and the reserved
`cairn_protocol` body guard. Every envelope, success and error, carries the
replying party's `protocol` range. The accepted request view of every operation
includes the optional guard field (an integer from 1 to 9999), because the server
verifies and removes it before strict decoding. The canonical views omit it: only
a client whose minimum protocol is above 1 sends it. [api-compatibility.md](api-compatibility.md)
defines the compatibility policy and the change rules; this document does not
repeat them.

A test-only protocol build (`-tags cairn_protocol_min2`) serves a different
range, so the contract tests skip under it rather than describe it.

## Validation

The tests validate with `github.com/google/jsonschema-go` (draft 2020-12), not a
validator written for this generator. They pass the component schemas as `$defs`.
Conformance tests close generated struct schemas (`additionalProperties: false`)
so a reply field the contract does not describe fails. The published contract
keeps responses open.

Compatibility and versioning rules are defined in
[api-compatibility.md](api-compatibility.md).
