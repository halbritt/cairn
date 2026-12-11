# Authenticated local access

Use the authenticated API to give agents memory and coordination access without
providing database credentials. A provisioned token fixes the caller's identity,
collection, observation role, and delivery destination. Requests cannot widen
those permissions.

For transport and envelope details, see the [HTTP reference](reference/api-rest.md).
For setup, see [profile configuration](#configure-a-profile); for payloads, use
[offline help](#find-an-ordinary-request-format) or the [generated contract](api/openapi.json).

## Agent event operations

The [event fabric](agent-event-fabric.md) uses this same token-bound API. All
operations use POST with JSON. No request can select its publisher or inbox owner.

| Endpoint under `/v1/` | Request | Result |
|---|---|---|
| `event-publish` | request_id, optional repo, kind, ref `{record_id,version}`, destination `{type,name}`, optional causation_id/correlation_id | Durable immutable event |
| `event-notice-flush` | request_id, event_id | Original publisher's durable flush decision for a deferred routine notice |
| `event-next` | optional repo/agent/lease_seconds | `{delivery: null}` or a leased delivery |
| `event-complete` | request_id, delivery_id, lease_id, disposition, optional code/draft | Terminal delivery with optional result reference |
| `event-retry`, `event-renew` | delivery_id, lease_id, optional lease_seconds for renew | Updated delivery |
| `event-subscribe` | request_id, optional repo/agent, topic, active | Subscription state |
| `event-subscriptions` | optional repo/agent, topic as exclusive cursor, limit | subscriptions, next_topic, more |
| `event-list` | optional repo/agent/topic, after numeric position, limit | events, next_after, more |
| `event-inspect` | event_id, optional after delivery UUID, limit | Event and visible recipient handling reports |
| `event-metrics` | optional repo/agent | Publication and inbox counters |
| `event-pressure` | optional repo, after recipient principal, limit | Own pressure, closure availability and rate-state diagnostic |
| `event-fanout` | optional repo, after numeric position, limit | Own publications' snapshotted fanout; events, next_after, more |
| `event-admission-preview` | optional repo, destination `{type,name}` for agent or topic | Read-only forecast with would_refuse, unevaluated and unsupported dimensions |
| `event-closures` | optional repo, state, obligation, after reservation UUID, limit | Own visible reservations, counts, next_after, more |
| `event-close-replies` | request_id, optional repo, reason, items `[{reservation_id,expected_revision}]` | Atomically closed reply reservations |

The raw JSON form is `cairn agent OPERATION < request.json`; the top-level event
commands are flag-based aliases. Subscription lists include inactive membership.
Completed deliveries remain in event history. Status never exposes lease tokens.
An expired or replaced lease returns HTTP 409 / `STALE_LEASE`. Completion request
retries return the original result, with no duplicated result note.

Pressure and closure reads are scoped to the authenticated principal or selected
session, and fanout reads cover that publisher's events. They cannot select
another inbox. Hosted visibility still applies. A preview is not authorization
or a reservation: source eligibility and validated closure eligibility remain
unevaluated, and private recipient counts stay undisclosed. Read the returned
availability/state labels; absent counts do not mean zero.

`event-close-replies` closes 1–100 reserved reply obligations owned by the
publisher, with expected revisions and a reason. It does not cancel request
deliveries, close an open response group, or cancel a wait. A waiting
`request_response` wait also blocks explicit close until it is cancelled. See
[closure reservations](closure-reservations.md) for the exact close rules.

Remote availability depends on each operation's catalog contract (for example,
`event-metrics`, `event-retry`, and `handoff-request-status` are local-host-only
and unavailable to remote machine profiles; `event-next` requires an explicit
agent session on a remote profile). Policy configuration,
collection-wide pressure/fanout, refusal counters and reconciliation remain
operator-only, without agent API routes. See [event admission](event-admission.md),
[operator commands](commands.md#event-admission-and-closure-administration), the
[HTTP reference](reference/api-rest.md), and the [OpenAPI contract](api/openapi.json)
for the complete event, session, wait, status, team, and ledger operation catalog.
Capacity failures preserve typed `admission` details in the error envelope;
[HTTP failure handling](reference/api-rest.md#responses-and-failures) explains
retry guidance and the relay header limitation.

## Memory API

JSON request text must be valid UTF-8 with paired Unicode surrogate escapes.
Malformed text that would decode with replacement characters returns
`INVALID_REQUEST` before the operation runs. Valid pairs, literal backslashes
and explicit U+FFFD characters are preserved. Authentication, body limits,
unknown-field rejection and the one-request rule still apply.

`cairn serve` exposes a Unix socket, mode 0600, in an owner-only directory.
Identity comes from a bearer token whose SHA-256 digest is in an owner-only
configuration file. Requests cannot choose principal, observer role or destination.
The `agent` role records testimony; `observer` also records host-observed spawn,
terminal, delivery, outcome, binding, coverage and task-state facts. Neither role
has operator authority endpoints or access to database credentials.

## Find an ordinary request format

Use local help before preparing a JSON request:

```sh
cairn agent --help
cairn agent search --help
cairn agent remember --help
cairn agent pull --help
cairn agent pull-evidence --help
cairn agent replace --help
cairn agent history --help
cairn agent assess-run --help
```

Help prints readable text and exits successfully without reading stdin, resolving
a home directory, opening credentials or contacting the API. Flag help for
`search`, `remember`, `pull`, and `pull-evidence` is generated from the same flag
definitions used by normal execution, and includes positional usage.
Hand-written JSON-operation help with examples covers `edit`, `revise`, `append`,
`replace`, `set-sections`, `cite`, `history`, `assessments`, `assessments-page`,
`assess-run`, `recompile`, `explain-page`, and session/coordination JSON
operations; every other operation in the API catalog has derived offline help
from its declared specification, and `-h` also works. Replace example
placeholders with actual values, then pass one JSON request on stdin. Connection
flags go before the operation. Normal responses retain their JSON envelope and
existing access checks.

The API's `edit` requires a complete `draft`; use `revise` for a body-only
replacement. Native `cairn_edit` combines those choices in a different tool
interface. Help explains this distinction and exact-request retries; a stale
`expected_version` still requires a fresh read and reconciliation.

## Add writer-supplied retrieval hints

When useful task wording is absent from a note, a writer may add a short final
paragraph to its existing body:

```text
Retrieval hints (writer-supplied): repeated camera imports; duplicate image cleanup.
```

Use a few concrete phrases, at most about five. This is an optional authoring
convention, not a new field, parser or server limit. Keep the substantive
guidance, prerequisites, exclusions and verification context in the main prose.
Do not add unrelated keywords, private vocabulary to a shareable note, or phrases
merely to fill a quota. Existing whole-body limits apply.

The phrases are ordinary body text. They can affect lexical and semantic
discovery, body hashes, duplicate detection and previews. They do not establish
applicability, currentness, authority or permission, and they cannot bypass
scope, destination or eligibility checks. A preview may show only a hint or omit
it entirely; pull and check the substantive guidance before relying on it.

Save and revise hints through the existing body operations. Full body replacement
removes any omitted hints; correct or remove stale phrases instead of appending
contradictory lists. Hints share the note's version history and sensitivity.
Earlier versions and retained receipts keep their original bytes. There is no
background enrichment or collection-wide backfill of existing notes.

Lifecycle capture may use concrete wording from the supplied episode when it
already selects a reusable memory. It may add up to three grounded phrases if
that wording is absent from the main prose. It must preserve prerequisites and
exclusions, omit hints before shortening substantive guidance, and never create
or revise a memory solely to add hints. This does not update the rest of the
collection. Changing the capture prompt invalidates its selection fingerprint,
so a later eligible capture can revisit a previously captured excerpt and incur
another selector call; the same substantive-selection rule still applies.

This convention makes alternate writer vocabulary available to the existing
matcher. Improved discovery and task outcomes still require fresh evidence;
adding phrases alone does not demonstrate usefulness.

## Configure a profile

Create a local agent profile with `cairn profile create` (which writes the
private token under `event-profiles/` and records its SHA-256 digest in
`identities.json`; see [operator access configuration](operator/configuration.md#provision-identities)
for paths, identity fields, and role limits), then start the API daemon:

```sh
cairn profile create --name agent --repo "$PWD" --destination local
cairn serve
```

Repeating the same command confirms the existing profile without overwriting
it. For additional profiles,
add a distinct principal and token digest to the configuration; up to 32 profiles
are supported. Restart the server after changes (profile configuration and the
`CAIRN_SOURCE_OPENING_BINDING` principal list, see
[source openings](note-span-openings.md#enabling-binding-default-off), are read only
when the server starts; `cairn serve` keeps binding disabled when unset or `""`, and
deployments can enable it via systemd drop-in after readers and relays are upgraded, noting the
[irreversible downgrade floor](note-span-openings.md#disabling-versus-downgrading)). Use `destination: hosted` for a
profile whose retrieved context goes to a remote model. Hosted profiles cannot
read local record bodies or protected usage reports. As with the operator CLI,
this is a cooperative local trust boundary; it does not isolate hostile processes
sharing the same Unix account.

In another terminal, submit one JSON request to an agent operation:

```sh
cairn agent --profile agent create < note-request.json
cairn agent --profile agent compile < compile-request.json
```

`--profile NAME` selects `event-profiles/NAME.token` under `CAIRN_HOME` (or
`$HOME/.local/share/cairn`), matching the `cairn profile create` recipe above.
`--token-file FILE` and `--socket PATH` select another provisioned credential or
socket. Omitting `--profile` and `--token-file` falls back to root
`agent.token` on an unenrolled setup, and each omitted flag uses its default
directory; supplying both paths avoids home-directory lookup, so an agent with
neither environment variable can still connect. An explicitly empty path returns `INVALID_REQUEST`; an invalid
explicit token path is not replaced with the default token. The agent client
never opens the database. Use the same request UUID for a transport retry. The
server has bounded request bodies and deadlines; an HTTP write failure does not roll back a committed mutation.

Token-file I/O failures return `CLIENT_SETUP_FAILED`, with a message directing
the caller to check the configured path and access. Unix socket dial failures
return `API_CONNECTION_FAILED`, directing the caller to check the socket and
service. Both use CLI exit 7 without printing the private path or credentials.
Existing token validation still refuses unsafe sources; empty, oversized and
non-owner-only files return `INVALID_REQUEST`. MCP startup reports token setup
failure on stderr with exit 1; connected MCP sessions report dial failures as
tool errors.

These codes describe the failing client operation, not an entire run's effects.
An API dial failure after earlier run steps retains `API_CONNECTION_FAILED`
and exit 7 rather than falling back to `RUN_FAILED`. Inspect any returned
receipt, `process_state` and pending run artifacts before further action. Requests
are not automatically retried, and a lost response after connecting is not
classified as a dial failure. Trusted Go callers can still inspect the original
OS or cancellation cause with `errors.Is`/`errors.As`; rendered messages omit it.

Encoded JSON limits are 512 KiB for ordinary `create`, `edit`, `revise`, `append` and `event-complete`,
1 MiB for `replace` and `set-sections`, 8 MiB for `evidence`, and 128 KiB for other API operations. The larger envelopes
accommodate the existing 64 KiB decoded note and 1 MiB decoded evidence limits,
including JSON escaping and metadata. They do not increase stored source sizes
or retrieval budgets. The agent CLI, API client and server share these limits;
the store still validates size, repository and sensitivity. `agent remember`
uses `create`; native capture/edit tools use these same operations. Trusted local
JSON `create`, `edit`, `revise` and `append` also accept 512 KiB envelopes;
`replace` and `set-sections` accept 1 MiB envelopes.
Oversized envelopes, including excess trailing whitespace, are refused before a
write or retry reservation.

## Save an ordinary note

With a provisioned agent token, save text without constructing a `create` request:

```sh
cairn agent --profile agent remember --kind lesson --shareable 'Run make test-integration for storage changes.'
```

`remember` is a client command that calls the existing `/v1/create` endpoint.
The server still checks repository scope, assigns the writer and witness, and
creates an ordinary A record. It does not promote the note or authorize an
instruction. The returned record is the server's normal `create` response.

Both `cairn remember` and `cairn agent remember` accept the same note options:

| Option | Default or behavior |
| --- | --- |
| `--repo REPO` | Current working directory; must match the agent's provisioned repository. |
| `--task TASK`, `--run RUN` | `*`, so the note can apply to later tasks/runs in that repository. |
| `--kind KIND` | `note`; ordinary kinds include `lesson`, `procedure`, `decision`, and `preference`. |
| `--shareable` | Omitted: local-only. Explicit: eligible for hosted delivery. |
| `--request-id UUID` | A fresh UUID per invocation unless supplied. |
| `--stdin` | Read note text from standard input, preserving line breaks. Cannot be combined with note arguments. |

For retryable capture, generate the request ID before the first attempt and
reuse it with the same options and text:

```sh
capture_request="$(python3 -c 'import uuid; print(uuid.uuid4())')"
cairn agent --profile agent remember --shareable --request-id "$capture_request" 'Check integration before shipping storage changes.'
```

Repeating the second command returns the same record. Changing its text or scope
with that request ID returns `IDEMPOTENCY_CONFLICT`. Omitting `--request-id` on
repeated invocations creates separate notes. Authentication owns the request-ID
namespace; two writers do not share retry identity.

For a file you have explicitly chosen to capture:

```sh
capture_request="$(python3 -c 'import uuid; print(uuid.uuid4())')"
cairn agent --profile agent remember --request-id "$capture_request" --stdin < note.txt
```

Use a new request ID for a new note. Empty/blank input, invalid UTF-8, input over
65,536 bytes, or a mixture of `--stdin` and argument text returns `INVALID_REQUEST`.
The API's encoded-request size limit still applies. A note that begins with a
hyphen can follow `--`, as in `cairn agent --profile agent remember -- '-literal note text'`.
No directory scan, implicit stdin capture, or automatic shareability is added.

Use a profile configured with `destination: hosted` when the retrieved material
will enter a hosted model. Passing `--shareable` on a write does not change the
profile's read destination. An ordinary hosted agent can save a note and later
search/pull another writer's shareable note within the same authorized repository.

## API operations

Authenticated `version` takes `{}` and reports the running API executable without
reading repository data. `cairn agent ... version` also reports its own CLI build
and needs no stdin request. [Build identity and limitations](build-identity.md).
Authenticated `clients` takes `{}` or `{"limit":1..128}` (defaulting to `50` when omitted) and lists only the caller's
own volatile client observations; see [observed clients](client-observations.md).

Selected core memory, observation, and session-scoped operations include
`create`, `edit`, `revise`, `append`, `replace`, `set-sections`, `cite`,
`workstream-checkpoint`, `delete`, ordinary `supersede`, `compile`, `recompile`,
`explain-page`, `index`, `index-refs`, `expand`, `expand-evidence`,
`source-retain`, `source-list`, `source-drop`, `source-emitted`, `get`,
`history`, `evidence`, `usage`, `usage-coverage`, `capture-observation`,
`delivery-observation`, `refusal-stats`; `landing-notice` for the `git-land`
profile only ([landing notices](git-integration.md#landing-notices));
local-profile-only `conflicts`, `conflict`, `preview-retract`, `supersession`,
`capture-observations`, `evidence-impact`, `check-evidence`, `refusal`,
`use-report`, `telemetry-report`, and `run-report`; local-host-only `run-status`,
`assess-run`, `assessments`, `assessments-page`; observer-only `spawn`,
`terminal`, `task-state`, `bind-run`, `run-package`, `run-index`, `claim-run`,
`link-run-retrieval`, `register-context`, `delivery`, and `outcome`; and
campaign/role endpoints including `dispatch-status`, `documentarian-*`, and
`ledger-delta*`. Ordinary agent profiles, local or remote, may also report
their own lifecycle hook's `recall-observation` (metrics only; see
[recall latency and selector cost](use-outcome-loop.md#recall-latency-and-selector-cost));
the protected `use-report` that shows it stays local-profile-only. See the
[HTTP reference](reference/api-rest.md) and [OpenAPI contract](api/openapi.json)
for the complete 146-operation catalog (including event, session, wait, status,
team, and ledger endpoints). All use `POST /v1/OPERATION` with JSON
matching the corresponding core request. `get` takes `record_id`.
`history` lists bounded retained version metadata or reads one exact body (optionally
as a byte excerpt with `span`), under
current repository/destination restrictions. See [record history](record-history.md)
for paging and historical-inspection limits.
`recompile` takes the original `receipt_id`, `query` and optional `entities`, with
no request UUID. It returns a historical package only to the original caller and
destination, subject to current privacy and forgetting checks. See
[historical reconstruction](currentness-and-replay.md#recompile-a-retained-read-set).
`explain-page` takes `receipt_id`, optional `limit` (default 20, maximum 100),
and an optional `after_record_id`/`after_version` cursor pair. It returns bounded
historical candidate metadata without bodies or new delivery rights. Every page
checks current disclosure for the entire retained evaluated set; one unavailable
candidate refuses the whole inspection, and
[expired detail](candidate-retention.md) refuses with `CANDIDATE_DETAIL_EXPIRED`. See
[candidate inspection](currentness-and-replay.md#inspect-retained-candidate-decisions)
for continuation, byte limits and the distinction from verified reconstruction.
`assessments` takes `receipt_id` and returns the receipt owner's full assessment versions
in ascending order, including reasons and evidence IDs. The profile's repository
and destination must match the receipt. It returns no evidence or package bodies;
an owned receipt with no assessments returns `[]`. It explicitly refuses more
than 1,000 versions. `assessments-page` takes `receipt_id`, optional
`after_version` (initially 0) and optional `limit` (default 100, maximum 1,000).
Its response has `assessments`, `more` and `next_after_version`; pass the latter
as `after_version` while `more` is true. Each page repeats the repository,
owner and destination checks. See the
[review path](use-outcome-loop.md#qualitative-and-cumulative-review) for use and limits.
`assess-run` checks the same current repository and original destination before
applying a write or replaying its cached response. Changing a principal's binding
does not authorize access to the earlier binding's receipts; mismatches return
`AUTHORITY_DENIED`. This is enforced by the API's `AssessRunForDestination` path;
the trusted direct-store `AssessRun` interface is unchanged.
The [expansion contract](index-and-pull.md) binds
body/evidence pulls to an indexed version and one shared session budget. `compile` takes
no destination field; the configured profile owns that decision. An observer may
designate a configured ordinary `expansion_reader` when creating an index.
The [observed index contract](observed-index.md) preserves receipt ownership and
requires matching repository and destination. A hosted profile
cannot use the protected `use-report` or `run-report` endpoints. The server checks repository scope
at the store boundary as well as endpoint authorization. SIGTERM shuts down
requests and removes the owned socket; a second listener cannot replace it.

[Supersession](supersession.md) on the agent endpoint requires an A source and
omits `grant_id`. B supersession uses the operator CLI. The preview and
supersession inspection endpoints take `record_id`; a preview belongs to the
authenticated caller that obtained it.

An observer can use [the authenticated process runner](authenticated-runner.md)
with `cairn agent --token-file OBSERVER_TOKEN run ...`, without opening the database.
The server records observations; commands execute on the client host.

An observer may reserve one launch with `claim-run` and a `receipt_id`. The
receipt must belong to that observer. Repeated claims do not authorize another
execution; ambiguous responses require [owner-only run status](run-status.md)
using the same profile and receipt ID. The read grants no launch permission. [Restore fences](restore-fencing.md)
make old receipts unusable for new claims without changing historical outcomes.

### Counting refusals

Each refused operation writes one JSON line to the API's standard error, with `event`,
`operation`, `code` and `status`. An untyped failure can also carry `cause`:
`context_deadline` (the 30-second request deadline), `client_cancel` (the caller
disconnected) or `sqlstate_XX` (the PostgreSQL SQLSTATE class). The line never carries
a message or request content.

When the request context ends, the operation is abandoned and any uncommitted
transaction rolls back. It is reported as `TIMEOUT` (HTTP 504, CLI exit 4) with a fixed message, and is
never reported as `STORE_ERROR` (HTTP 500). Its outcome is not confirmed, so retry with
the same request ID. Callers see refusals one at a time, so this is how to count them:

```sh
journalctl --user -u cairn-api -g '"event":"refusal"' --since -1d -o cat \
  | jq -r '[.operation,.code,(.cause // "")] | @tsv' | sort | uniq -c | sort -rn
```

Authenticated profiles can also read their own principal's volatile per-process refusal
counts directly from `POST /v1/refusal-stats` (`cairn agent refusal-stats [--operation OP] [--code CODE]`):
it returns `cairn.refusal-stats/1` with `principal`, `started_at`, `observed_at`,
`total_refusals`, `matched_refusals`, `dropped_refusals` and `rows` grouped by
`(operation, code, status)`. Unauthenticated requests and unknown endpoints are excluded,
and counts are isolated per `(principal, machine_id)`.

Routine exposure appends to `record_exposure` and shares
`record_exposure_barrier` without contending on `memory_record.use_generation`,
while lifecycle transitions drain exposures and advance `exposure_epoch`.
Compiles retain bounded retries across concurrent lifecycle changes, so a
`VERSION_CONFLICT` from `index` or `compile` means a search failed after eight
attempts against concurrent lifecycle mutations.

## User services

`deploy/` contains templates for this repository's dedicated PostgreSQL cluster
(`cairn-store.service`), Unix API (`cairn-api.service` and drop-in
`cairn-api-source-opening.conf`), and delivery starvation metrics
(`cairn-delivery-alerts.service` and `.timer`); see
[daemon deployment](operator/daemon-deployment.md) for service details. They
assume the checkout is `~/git/cairn`, the installed binary is
`~/.local/bin/cairn`, and the store is `~/.local/share/cairn`. Adjust those paths
before installation if your layout differs. The API requires the store service;
neither unit uses the host PostgreSQL cluster or opens a TCP listener.

After building/installing the binary and creating the owner-only identity/token
files described above, install `cairn-api.service` and `cairn-store.service`
into `~/.config/systemd/user/` and run `systemctl --user daemon-reload`. If the
dedicated cluster was started manually, back it up, then stop it with
`bash scripts/local-store.sh stop` before starting it under systemd.
Enable/start `cairn-api.service`; it brings up `cairn-store.service`. The store
service uses `CAIRN_BINARY` to run migrations with the installed binary.

```sh
systemctl --user enable --now cairn-api.service
systemctl --user status cairn-api.service cairn-store.service
journalctl --user -u cairn-api.service -n 30
```

The API runs for the user-manager lifetime. Whether that includes time before
login or after logout depends on the machine's existing user lingering policy.
Stopping the API leaves the dedicated store running. Stop the store service to
shut down both. Unit files, source code and generated credentials have separate
lifecycles; never commit the token/config files.

Deployment-specific options for `cairn-api.service` are applied via systemd
drop-ins rather than modifying the shared unit template:

- `--semantic-rust-config` configures the Rust semantic worker in `cairn serve`.
  With no semantic flag, `cairn serve` uses `CAIRN_HOME/semantic-rust/active-embed.json`
  if that owner-only file exists; pass `--no-semantic-rust` (mutually exclusive
  with `--semantic-rust-config`) or deactivate that file to run without the Rust
  worker.
- `CAIRN_SOURCE_OPENING_BINDING` is disabled when unset or `""` in `cairn serve`
  and can be enabled via drop-in ([`deploy/cairn-api-source-opening.conf`](../deploy/cairn-api-source-opening.conf))
  after readers and relays are upgraded; see
  [source openings](note-span-openings.md#enabling-binding-default-off).
- `deploy/cairn-delivery-alerts.service` and `.timer` run `cairn delivery-alerts`
  every ten minutes to publish starvation metrics for a Prometheus textfile
  scrape and Alertmanager routing (`systemctl --user enable --now cairn-delivery-alerts.timer`).
  Before installing both units, edit `StandardInputText` in the service template
  so `repo` names your collection and `prometheus_file` points to a `.prom` path
  in a node_exporter textfile directory writable by the service user. Cairn
  ships no alert rules; see [prometheus alerts](delivery-health.md#prometheus-alerts).

### Body-only revisions

`POST /v1/revise` accepts `request_id`, `record_id`, `expected_version`, `repo`
and `body`. It changes only an active A record's text while preserving its stored
draft metadata. The repository must match both the record and the authenticated
profile. It returns only `record_id` and `version`; no stored body or metadata is
returned by this endpoint. The same JSON is accepted by `cairn agent revise` and
the operator `cairn revise` command.

The version comparison and revision commit share the existing serializable edit
transaction. Exact request retries return the original revision, including after
a later edit. Changed intent under the same UUID returns `IDEMPOTENCY_CONFLICT`;
a new request based on an old version returns `VERSION_CONFLICT`. Read and
reconcile before submitting another revision. Full `edit` remains available when
changing other ordinary draft content is intentional.

### Append selected guidance

`POST /v1/append` accepts the same fields as `revise`, but `body` is a suffix.
It adds those bytes verbatim to the expected current version, preserving the
existing body, draft metadata and source citations. Supply separating whitespace
in the suffix. The suffix must contain non-whitespace text and the combined body
must fit 65,536 UTF-8 bytes. Overflow is refused without writing a version.

The same JSON works through `cairn agent append` and operator `cairn append`.
The native MCP and OpenCode `cairn_edit` tools use `append` instead of `body`
to select this mode:

```json
{
  "request_id": "NEW_REQUEST_UUID",
  "record_id": "PULLED_RECORD_UUID",
  "expected_version": 3,
  "append": "\n\nAdditional source-checked guidance.\n"
}
```

Supply exactly one of `body`, `append`, `replace`, `set_sections`, `draft` or
`evidence_citations` to MCP `cairn_edit` or OpenCode's native `cairn_edit`;
both accept the same edit modes. The API returns only
`record_id` and `version`; native tools also
return the request ID. The old body is not echoed. Exact retries return the
original revision even after later edits, without adding the suffix twice.
A changed suffix under the same request UUID conflicts. A stale expected version
requires a fresh read and reconciliation. Concurrent edits cannot silently replace
one another. Only active ordinary A records can be appended to; scope, sensitivity
and authority remain unchanged. Citations are retained, including degraded ones;
an appended sentence does not acquire verified support from that preservation.

Read the current note and check the addition against its guidance and sources.
Use append for a selected additive update; use replacement for corrections or
consolidation. Appending does not remove contradictions, obsolete guidance or
redundancy.

### Replace one exact passage

`POST /v1/replace`, `cairn agent replace` and `cairn replace` accept
`request_id`, `record_id`, `expected_version`, `repo`, `old_text` and `new_text`.
The current active A note must contain exactly one occurrence of `old_text`.
Matching is literal and case-sensitive, with no whitespace or Unicode
normalization. Overlapping occurrences also make the request ambiguous.
Supply enough surrounding text to identify the intended passage.

The native `cairn_edit` tool fixes the repository from configuration and takes:

```json
{
  "request_id": "NEW_REQUEST_UUID",
  "record_id": "PULLED_RECORD_UUID",
  "expected_version": 3,
  "replace": {
    "old_text": "Run the old command.",
    "new_text": "Run the corrected command."
  }
}
```

Supply `replace` as the only edit mode. `old_text` must be nonempty;
`new_text` must be supplied, and may be an empty string to remove the passage.
Both fields have a 65,536-byte limit. The final body must remain nonblank and
fit 65,536 bytes; the request envelope allows 1 MiB for escaped old and new text.
A missing or ambiguous passage, omitted/null `new_text`, invalid text or an
invalid final body returns `INVALID_REQUEST` without a new version. Read the
current note and reconcile the request. A stale version returns `VERSION_CONFLICT`
even if the old passage no longer matches.

All other body bytes, draft metadata and source citations are preserved. The
operation uses the ordinary edit transaction and returns the new record ID and
version, without echoing the body. Exact retries return the original result even
after later edits; changed arguments with the same request ID conflict. Existing
full-body, append and draft edits retain their own retry identities.

This is selected text correction, not merging or automatic contradiction review.
Retained citations do not certify the corrected wording. Earlier versions remain
available for comparison.

### Ordinary source citations

`POST /v1/cite` accepts `request_id`, `record_id`, `expected_version`, `repo`
and an explicit `evidence_citations` array. It creates a new A version with the
same body and metadata and replaces its references, returning only record ID and
version. Each nonempty citation uses a captured evidence ID, full SHA-256 and
optional byte spans. Empty `[]` clears current references; absent/null refuses.
The 128 KiB request limit applies. Text/full-draft edits preserve the existing
references.
See [ordinary citations](evidence-citations.md#ordinary-notes) for source checks,
retry behavior, native edit arguments and the qualification boundary.
